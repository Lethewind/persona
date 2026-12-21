package persona.spacepro

import android.content.Intent
import android.provider.Settings
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.hub.HubNetwork
import persona.core.hub.HubNetworkTransport
import persona.spacepro.platform.SpatialForegroundTracker
import persona.spacepro.platform.SpatialNetworkClassifier
import persona.spacepro.platform.SpatialNetworkSnapshotProvider
import persona.spacepro.state.SpatialAppController
import persona.spacepro.ui.SpatialConnectionRecoveryAction
import persona.spacepro.ui.SpatialRecoveryIntentSpec
import persona.spacepro.ui.buildSpatialRecoveryIntentSpecs
import persona.spacepro.ui.handleSpatialConnectionRecoveryAction
import java.io.File
import java.net.InetAddress
import java.net.UnknownHostException
import java.util.Collections
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave26ConnectivityRecoveryTest {

    @Test
    fun networkClassifierMapsTransportsOfflineStateLocalHostsAndStabilityRetry() {
        assertEquals(HubNetworkTransport.Wifi, SpatialNetworkClassifier.classifyTransport(hasWifi = true, hasCellular = false))
        assertEquals(HubNetworkTransport.Wifi, SpatialNetworkClassifier.classifyTransport(hasWifi = true, hasCellular = true))
        assertEquals(HubNetworkTransport.Cellular, SpatialNetworkClassifier.classifyTransport(hasWifi = false, hasCellular = true))
        assertEquals(HubNetworkTransport.Other, SpatialNetworkClassifier.classifyTransport(hasWifi = false, hasCellular = false))

        val offline = SpatialNetworkClassifier.buildHubNetwork(
            networkId = null,
            hasWifi = false,
            hasCellular = false,
            needsLocalNetworkPermission = false,
            localNetworkPermissionGranted = true,
        )
        assertFalse(offline.available)
        assertEquals(SpatialNetworkClassifier.OFFLINE_NETWORK_ID, offline.id)
        assertEquals(HubNetworkTransport.Other, offline.transport)

        val wifiRestricted = SpatialNetworkClassifier.buildHubNetwork(
            networkId = "net-42",
            hasWifi = true,
            hasCellular = false,
            needsLocalNetworkPermission = true,
            localNetworkPermissionGranted = false,
            localHosts = setOf("studio.example.test"),
        )
        assertTrue(wifiRestricted.available)
        assertEquals("net-42", wifiRestricted.id)
        assertTrue(wifiRestricted.homeWifi)
        assertFalse(wifiRestricted.localNetworkPermissionGranted)
        assertEquals(setOf("studio.example.test"), wifiRestricted.localHosts)
        assertEquals(HubNetworkTransport.Wifi, wifiRestricted.transport)

        val hosts = SpatialNetworkClassifier.extractCandidateHosts(
            listOf(
                "https://studio.example.test:8443/api",
                "http://studio.example.test:9000",
                "not a url",
                "  ",
                "https://relay.example.org/ws",
            ),
        )
        assertEquals(setOf("studio.example.test", "relay.example.org"), hosts)

        // Uses RFC 5737 TEST-NET addresses to verify local-prefix matching and DNS error isolation.
        val localAddr = InetAddress.getByAddress(byteArrayOf(198.toByte(), 51, 100, 10))
        val remoteAddr = InetAddress.getByAddress(byteArrayOf(203.toByte(), 0, 113, 25))
        val matched = SpatialNetworkClassifier.findLocalHosts(
            candidateUrls = listOf(
                "https://failing-dns.example.test",
                "https://local-hub.example.test:7700",
                "https://remote-hub.example.org:443",
            ),
            resolveAddresses = { host ->
                when (host) {
                    "failing-dns.example.test" -> throw UnknownHostException(host)
                    "local-hub.example.test" -> listOf(localAddr)
                    "remote-hub.example.org" -> listOf(remoteAddr)
                    else -> emptyList()
                }
            },
            isLocalAddress = { addr -> addr == localAddr },
        )
        assertEquals(setOf("local-hub.example.test"), matched)

        // Handoff race: onLost("A") initially reads stale "A" (filtered to null), then activeNetwork flips to "B".
        // Stability retry MUST re-capture and return "B" instead of dropping the final state to null.
        val handoffReads = ArrayDeque(listOf<String?>("A", "B", "B", "B"))
        val handoffSnapshot = SpatialNetworkClassifier.captureWithStabilityRetry(
            maxAttempts = 3,
            lostToken = "A",
            readActive = { handoffReads.removeFirstOrNull() ?: "B" },
            buildSnapshot = { token ->
                HubNetwork(
                    id = token ?: SpatialNetworkClassifier.OFFLINE_NETWORK_ID,
                    available = token != null,
                    transport = if (token != null) HubNetworkTransport.Wifi else HubNetworkTransport.Other,
                )
            },
        )
        assertEquals(
            HubNetwork(id = "B", available = true, transport = HubNetworkTransport.Wifi),
            handoffSnapshot,
        )

        // Clean onLost("A") when platform briefly returns stale "A" then null -> immediately resolves offline.
        val offlineReads = ArrayDeque(listOf<String?>("A", null))
        val lostSnapshot = SpatialNetworkClassifier.captureWithStabilityRetry(
            maxAttempts = 3,
            lostToken = "A",
            readActive = { offlineReads.removeFirstOrNull() },
            buildSnapshot = { token ->
                HubNetwork(
                    id = token ?: SpatialNetworkClassifier.OFFLINE_NETWORK_ID,
                    available = token != null,
                )
            },
        )
        assertEquals(HubNetwork(id = "offline", available = false), lostSnapshot)

        // Persistent flapping across all attempts returns null so an unstable snapshot is skipped.
        var tick = 0
        val flapping = SpatialNetworkClassifier.captureWithStabilityRetry(
            maxAttempts = 3,
            readActive = { "net-${tick++}" },
            buildSnapshot = { token -> HubNetwork(id = token ?: "offline", available = token != null) },
        )
        assertNull(flapping)
    }

    @Test
    fun foregroundTrackerHandlesMultiWindowOverlapDuplicateCallbacksAndDestroyCleanup() {
        val tracker = SpatialForegroundTracker()
        val mainActivity = Any()
        val qrActivity = Any()
        val ghostActivity = Any()

        assertFalse(tracker.isForeground)
        assertEquals(0, tracker.startedCount)

        // 0 -> 1 transitions to foreground and requests wake.
        val t1 = tracker.onActivityStarted(mainActivity)
        assertTrue(t1.isForeground)
        assertTrue(t1.becameForeground)
        assertTrue(t1.changed)
        assertEquals(1, tracker.startedCount)

        // Duplicate start on same activity instance is idempotent.
        val dup = tracker.onActivityStarted(mainActivity)
        assertTrue(dup.isForeground)
        assertFalse(dup.becameForeground)
        assertFalse(dup.changed)
        assertEquals(1, tracker.startedCount)

        // Second activity starting + first stopping keeps foreground continuously (1 -> 2 -> 1).
        val t2 = tracker.onActivityStarted(qrActivity)
        assertTrue(t2.isForeground)
        assertFalse(t2.becameForeground)
        assertFalse(t2.changed)
        assertEquals(2, tracker.startedCount)

        val t3 = tracker.onActivityStopped(mainActivity)
        assertTrue(t3.isForeground)
        assertFalse(t3.becameForeground)
        assertFalse(t3.changed)
        assertEquals(1, tracker.startedCount)

        // Unknown activity stop is a safe no-op.
        val unknownStop = tracker.onActivityStopped(ghostActivity)
        assertTrue(unknownStop.isForeground)
        assertFalse(unknownStop.changed)
        assertEquals(1, tracker.startedCount)

        // Destroying last remaining activity without prior onStop still cleanly leaves foreground (1 -> 0).
        val t4 = tracker.onActivityDestroyed(qrActivity)
        assertFalse(t4.isForeground)
        assertFalse(t4.becameForeground)
        assertTrue(t4.changed)
        assertEquals(0, tracker.startedCount)

        // Returning to foreground again (0 -> 1) triggers wake.
        val t5 = tracker.onActivityStarted(mainActivity)
        assertTrue(t5.isForeground)
        assertTrue(t5.becameForeground)
        assertTrue(t5.changed)

        tracker.reset()
        assertFalse(tracker.isForeground)
        assertEquals(0, tracker.startedCount)
    }

    @Test
    fun controllerForwardsForegroundWakeNullIsolationAndCallbackRegistrationDiagnostic() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val controller = SpatialAppController(scope = backgroundScope)
        controller.networkRefreshDispatcherForTest = dispatcher

        assertFalse(controller.isSystemNetworkCallbackRegistered)
        controller.setSystemNetworkCallbackRegistered(true)
        assertTrue(controller.isSystemNetworkCallbackRegistered)
        controller.setSystemNetworkCallbackRegistered(false)
        assertFalse(controller.isSystemNetworkCallbackRegistered)

        val deliveredNetworks = mutableListOf<HubNetwork>()
        val deliveredForeground = mutableListOf<Pair<Boolean, Boolean>>()
        controller.networkUpdateSinkForTest = { deliveredNetworks += it }
        controller.foregroundUpdateSinkForTest = { fg, wake -> deliveredForeground += fg to wake }

        // 1) Foreground & wake forwarding.
        controller.onAppForegroundChanged(foreground = false, wake = false)
        assertFalse(controller.lastKnownForegroundForTest())
        controller.onAppForegroundChanged(foreground = true, wake = true)
        assertTrue(controller.lastKnownForegroundForTest())
        assertEquals(listOf(false to false, true to true), deliveredForeground)

        // 2) Sequential network transitions (Wifi -> Offline).
        val wifiNet = HubNetwork(id = "wifi-1", available = true, transport = HubNetworkTransport.Wifi)
        val offlineNet = HubNetwork(id = "offline", available = false, transport = HubNetworkTransport.Other)
        var currentSnapshot: HubNetwork? = wifiNet
        controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ -> currentSnapshot }

        controller.refreshSystemNetwork()
        runCurrent()
        assertEquals(wifiNet, controller.lastKnownNetworkForTest())
        assertEquals(listOf(wifiNet), deliveredNetworks)

        currentSnapshot = offlineNet
        controller.refreshSystemNetwork()
        runCurrent()
        assertEquals(offlineNet, controller.lastKnownNetworkForTest())
        assertEquals(listOf(wifiNet, offlineNet), deliveredNetworks)

        // 3) Null snapshot (persistent flapping) does NOT overwrite lastKnownNetwork.
        deliveredNetworks.clear()
        controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ -> null }
        controller.refreshSystemNetwork()
        runCurrent()
        assertEquals(offlineNet, controller.lastKnownNetworkForTest())
        assertTrue(deliveredNetworks.isEmpty())

        // 4) Exception inside snapshot provider is isolated and subsequent refresh still succeeds.
        controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ ->
            throw IllegalStateException("simulated_connectivity_error")
        }
        controller.refreshSystemNetwork()
        runCurrent()
        assertEquals(offlineNet, controller.lastKnownNetworkForTest())

        controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ -> wifiNet }
        controller.refreshSystemNetwork()
        runCurrent()
        assertEquals(wifiNet, controller.lastKnownNetworkForTest())
    }

    @Test
    fun controllerEnforcesInFlightSequenceIdentityAndTeardownFencesOnRealDispatcher() {
        val realScope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val controller = SpatialAppController(scope = realScope)
            controller.networkRefreshDispatcherForTest = Dispatchers.Default

            val staleWifi = HubNetwork(id = "stale-wifi", available = true, transport = HubNetworkTransport.Wifi)
            val freshCell = HubNetwork(id = "fresh-cell", available = true, transport = HubNetworkTransport.Cellular)
            val staleAfterTeardown = HubNetwork(id = "stale-teardown", available = false)

            // 1) In-flight cancellation when superseded by a newer refresh: job #1 blocks inside capture() while
            // job #2 cancels it and commits freshCell; after job #1 unblocks, staleWifi MUST NOT overwrite freshCell.
            val delivered = Collections.synchronizedList(mutableListOf<HubNetwork>())
            val firstEntered = CountDownLatch(1)
            val releaseFirst = CountDownLatch(1)
            val firstExited = CountDownLatch(1)
            val freshDelivered = CountDownLatch(1)
            var callIndex = 0

            controller.networkUpdateSinkForTest = { net ->
                delivered += net
                if (net == freshCell) freshDelivered.countDown()
            }
            controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ ->
                val idx = synchronized(this) { callIndex++ }
                if (idx == 0) {
                    firstEntered.countDown()
                    releaseFirst.await(3, TimeUnit.SECONDS)
                    try {
                        staleWifi
                    } finally {
                        firstExited.countDown()
                    }
                } else {
                    freshCell
                }
            }

            controller.refreshSystemNetwork()
            assertTrue("First capture must start in-flight", firstEntered.await(3, TimeUnit.SECONDS))
            controller.refreshSystemNetwork()
            assertTrue("Second capture must commit freshCell while first is blocked", freshDelivered.await(3, TimeUnit.SECONDS))
            releaseFirst.countDown()
            assertTrue("First capture must exit after unblock", firstExited.await(3, TimeUnit.SECONDS))
            val barrier = HubNetwork(id = "barrier-1", available = true, transport = HubNetworkTransport.Wifi)
            val barrierDone = CountDownLatch(1)
            controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ -> barrier }
            controller.networkUpdateSinkForTest = { net ->
                delivered += net
                if (net == barrier) barrierDone.countDown()
            }
            controller.refreshSystemNetwork()
            assertTrue(barrierDone.await(3, TimeUnit.SECONDS))
            assertEquals(listOf(freshCell, barrier), delivered)
            assertEquals(barrier, controller.lastKnownNetworkForTest())

            // 1b) Direct uncancelled sequence fence (mutating `networkRefreshSeq.get() != seq` fails this test):
            // Advances networkRefreshSeq mid-capture WITHOUT cancelling the job or changing lifecycleGen, then joins it.
            delivered.clear()
            val seqEntered = CountDownLatch(1)
            val seqRelease = CountDownLatch(1)
            controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ ->
                seqEntered.countDown()
                seqRelease.await(3, TimeUnit.SECONDS)
                staleWifi
            }
            controller.networkUpdateSinkForTest = { delivered += it }
            controller.refreshSystemNetwork()
            assertTrue(seqEntered.await(3, TimeUnit.SECONDS))
            val seqJob = controller.networkRefreshJobForTest()!!
            controller.advanceNetworkRefreshSeqForTest()
            assertTrue("Sequence-fence job must remain uncancelled so it reaches the mutex fence", seqJob.isActive)
            seqRelease.countDown()
            runBlocking { seqJob.join() }
            assertFalse("Sequence-fence job must finish normally (not cancelled)", seqJob.isCancelled)
            assertTrue("Uncancelled job with stale sequence MUST be fenced", delivered.isEmpty())
            assertEquals(barrier, controller.lastKnownNetworkForTest())

            // 1c) Direct uncancelled lifecycleGen fence (mutating `runtime.lifecycleGen != expectedGen` fails this test):
            // Advances lifecycleGen mid-capture WITHOUT cancelling the job or advancing networkRefreshSeq, then joins it.
            delivered.clear()
            val genEntered = CountDownLatch(1)
            val genRelease = CountDownLatch(1)
            controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ ->
                genEntered.countDown()
                genRelease.await(3, TimeUnit.SECONDS)
                staleAfterTeardown
            }
            controller.networkUpdateSinkForTest = { delivered += it }
            controller.refreshSystemNetwork()
            assertTrue(genEntered.await(3, TimeUnit.SECONDS))
            val genJob = controller.networkRefreshJobForTest()!!
            controller.advanceLifecycleGenForTest()
            assertTrue("LifecycleGen-fence job must remain uncancelled so it reaches the mutex fence", genJob.isActive)
            genRelease.countDown()
            runBlocking { genJob.join() }
            assertFalse("LifecycleGen-fence job must finish normally (not cancelled)", genJob.isCancelled)
            assertTrue("Uncancelled job with stale lifecycleGen MUST be fenced", delivered.isEmpty())
            assertEquals(barrier, controller.lastKnownNetworkForTest())

            // 2) Direct uncancelled connection-identity fence (mutating `currentIdentity !== expectedIdentity` fails this test):
            // Identity swaps mid-capture WITHOUT cancelling the job, advancing seq, or changing lifecycleGen, then joins it.
            delivered.clear()
            val connA = Any()
            val connB = Any()
            val activeConnRef = AtomicReference<Any?>(connA)
            controller.activeConnectionIdentityOverrideForTest = { activeConnRef.get() }
            val idEntered = CountDownLatch(1)
            val idRelease = CountDownLatch(1)
            controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ ->
                idEntered.countDown()
                idRelease.await(3, TimeUnit.SECONDS)
                staleWifi
            }
            controller.networkUpdateSinkForTest = { delivered += it }
            controller.refreshSystemNetwork()
            assertTrue(idEntered.await(3, TimeUnit.SECONDS))
            val idJob = controller.networkRefreshJobForTest()!!
            activeConnRef.set(connB) // swap connection identity while capture is in flight
            assertTrue("Identity-fence job must remain uncancelled so it reaches the mutex fence", idJob.isActive)
            idRelease.countDown()
            runBlocking { idJob.join() }
            assertFalse("Identity-fence job must finish normally (not cancelled)", idJob.isCancelled)
            assertTrue("Uncancelled job with stale connection identity MUST be fenced", delivered.isEmpty())
            assertEquals(barrier, controller.lastKnownNetworkForTest())

            // 3) In-flight teardown cancellation + fence: exitDemo() cancels and bumps lifecycleGen + seq mid-capture.
            controller.activeConnectionIdentityOverrideForTest = null
            delivered.clear()
            val tdEntered = CountDownLatch(1)
            val tdRelease = CountDownLatch(1)
            controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ ->
                tdEntered.countDown()
                tdRelease.await(3, TimeUnit.SECONDS)
                staleAfterTeardown
            }
            controller.networkUpdateSinkForTest = { delivered += it }
            controller.refreshSystemNetwork()
            assertTrue(tdEntered.await(3, TimeUnit.SECONDS))
            val tdJob = controller.networkRefreshJobForTest()!!
            controller.exitDemo()
            tdRelease.countDown()
            runBlocking { tdJob.join() }
            assertTrue("Teardown MUST cancel or fence any in-flight refresh without committing stale network", delivered.isEmpty())
            assertEquals(barrier, controller.lastKnownNetworkForTest())
        } finally {
            realScope.cancel()
        }
    }

    @Test
    fun recoveryIntentSpecsAndActionRouterVerifyAndroidActionsFlagsUrisAndFallbacks() {
        val pkg = "com.example.persona.spacepro"
        assertEquals(
            listOf(
                SpatialRecoveryIntentSpec(
                    action = Settings.ACTION_WIFI_SETTINGS,
                    dataScheme = null,
                    dataSsp = null,
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK,
                ),
                SpatialRecoveryIntentSpec(
                    action = Settings.ACTION_SETTINGS,
                    dataScheme = null,
                    dataSsp = null,
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK,
                ),
            ),
            buildSpatialRecoveryIntentSpecs(SpatialConnectionRecoveryAction.OpenNetworkSettings, pkg),
        )
        assertEquals(
            listOf(
                SpatialRecoveryIntentSpec(
                    action = Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                    dataScheme = "package",
                    dataSsp = pkg,
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK,
                ),
                SpatialRecoveryIntentSpec(
                    action = Settings.ACTION_SETTINGS,
                    dataScheme = null,
                    dataSsp = null,
                    flags = Intent.FLAG_ACTIVITY_NEW_TASK,
                ),
            ),
            buildSpatialRecoveryIntentSpecs(SpatialConnectionRecoveryAction.OpenAppSettings, pkg),
        )
        assertTrue(buildSpatialRecoveryIntentSpecs(SpatialConnectionRecoveryAction.None, pkg).isEmpty())
        assertTrue(buildSpatialRecoveryIntentSpecs(SpatialConnectionRecoveryAction.Reconnect, pkg).isEmpty())
        assertTrue(buildSpatialRecoveryIntentSpecs(SpatialConnectionRecoveryAction.RepairConnection, pkg).isEmpty())

        var reconnects = 0
        var pairings = 0
        val launched = mutableListOf<SpatialConnectionRecoveryAction>()

        handleSpatialConnectionRecoveryAction(
            action = SpatialConnectionRecoveryAction.None,
            onReconnect = { reconnects++ },
            onOpenPairing = { pairings++ },
            launchSettings = { a -> launched += a; true },
        )
        assertEquals(0, reconnects)
        assertEquals(0, pairings)
        assertTrue(launched.isEmpty())

        handleSpatialConnectionRecoveryAction(
            action = SpatialConnectionRecoveryAction.Reconnect,
            onReconnect = { reconnects++ },
            onOpenPairing = { pairings++ },
            launchSettings = { a -> launched += a; true },
        )
        assertEquals(1, reconnects)
        assertEquals(0, pairings)

        handleSpatialConnectionRecoveryAction(
            action = SpatialConnectionRecoveryAction.RepairConnection,
            onReconnect = { reconnects++ },
            onOpenPairing = { pairings++ },
            launchSettings = { a -> launched += a; true },
        )
        assertEquals(1, reconnects)
        assertEquals(1, pairings)

        // When system settings activity launches cleanly, do NOT trigger reconnect fallback.
        handleSpatialConnectionRecoveryAction(
            action = SpatialConnectionRecoveryAction.OpenNetworkSettings,
            onReconnect = { reconnects++ },
            onOpenPairing = { pairings++ },
            launchSettings = { a -> launched += a; true },
        )
        handleSpatialConnectionRecoveryAction(
            action = SpatialConnectionRecoveryAction.OpenAppSettings,
            onReconnect = { reconnects++ },
            onOpenPairing = { pairings++ },
            launchSettings = { a -> launched += a; true },
        )
        assertEquals(
            listOf(
                SpatialConnectionRecoveryAction.OpenNetworkSettings,
                SpatialConnectionRecoveryAction.OpenAppSettings,
            ),
            launched,
        )
        assertEquals(1, reconnects)

        // When system settings activity is unavailable (returns false), fall back cleanly to reconnect.
        handleSpatialConnectionRecoveryAction(
            action = SpatialConnectionRecoveryAction.OpenNetworkSettings,
            onReconnect = { reconnects++ },
            onOpenPairing = { pairings++ },
            launchSettings = { false },
        )
        assertEquals(2, reconnects)
    }

    @Test
    fun manifestDeclaresNetworkStatePermissionAndThreeLocalesHaveExactRecoveryStringParity() {
        val moduleRoot = resolveSpaceProModuleRoot()
        val manifestText = File(moduleRoot, "src/main/AndroidManifest.xml").readText()
        assertTrue(
            "AndroidManifest.xml must declare ACCESS_NETWORK_STATE for live ConnectivityManager callbacks",
            manifestText.contains("android.permission.ACCESS_NETWORK_STATE"),
        )

        val expectedKeys = listOf(
            "spacepro_connection_updating_badge",
            "spacepro_connection_updating_status",
            "spacepro_connection_waiting_network_badge",
            "spacepro_connection_waiting_network_status",
            "spacepro_connection_waiting_network_guidance",
            "spacepro_connection_local_network_badge",
            "spacepro_connection_local_network_status",
            "spacepro_connection_local_network_guidance",
            "spacepro_connection_cert_mismatch_badge",
            "spacepro_connection_cert_mismatch_status",
            "spacepro_connection_cert_mismatch_guidance",
            "spacepro_connection_revoked_badge",
            "spacepro_connection_revoked_status",
            "spacepro_connection_revoked_guidance",
            "spacepro_connection_action_wifi_settings",
            "spacepro_connection_action_app_settings",
            "spacepro_connection_action_repair",
        )
        val localeDirs = listOf("values", "values-zh", "values-ja")
        for (dir in localeDirs) {
            val xml = File(moduleRoot, "src/main/res/$dir/strings.xml").readText()
            assertFalse(
                "Dead unused string spacepro_sessions_offline should stay removed in $dir/strings.xml",
                xml.contains("""name="spacepro_sessions_offline""""),
            )
            for (key in expectedKeys) {
                val match = Regex("""<string name="$key">([^<]+)</string>""").find(xml)
                assertTrue("Missing or empty string key '$key' in $dir/strings.xml", match != null && match.groupValues[1].isNotBlank())
                if (dir == "values") {
                    assertFalse(
                        "Everyday-first English copy for '$key' must say 'Persona server', not 'hub'",
                        Regex("""\bhub\b""", RegexOption.IGNORE_CASE).containsMatchIn(match!!.groupValues[1]),
                    )
                }
            }
        }
    }

    private fun resolveSpaceProModuleRoot(): File {
        val candidates = listOf(
            File("."),
            File("android/spacepro"),
            File("spacepro"),
        )
        return candidates.first { File(it, "src/main/AndroidManifest.xml").isFile }
    }
}
