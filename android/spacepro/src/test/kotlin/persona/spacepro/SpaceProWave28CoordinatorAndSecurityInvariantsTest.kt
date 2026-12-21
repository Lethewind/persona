package persona.spacepro

import android.content.Context
import android.content.ContextWrapper
import android.content.SharedPreferences
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CoreText
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MachineMetrics
import persona.core.contracts.Resolution
import persona.core.contracts.SecondOpinionRequest
import persona.core.contracts.SecondOpinionResponse
import persona.core.contracts.SecondOpinionStatus
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.SessionReviewStartResponse
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.ComposerOperationException
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InteractionGoneException
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.RecordingMinutes
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.TopicPoint
import persona.core.domain.ShareRedact
import persona.core.domain.answer.AnswerAction
import persona.core.domain.tasks.SessionReviewPresentation
import persona.core.hub.HubNetwork
import persona.core.hub.HubNetworkTransport
import persona.core.hub.HubWebViewAuth
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoState
import persona.spacepro.platform.SpatialNetworkSnapshotProvider
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.HubTlsPin
import persona.spacepro.state.SecureHubStore
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialApprovalAndReviewCoordinator
import persona.spacepro.state.SpatialDictationOwner
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SpatialParityCoordinator
import persona.spacepro.state.SpatialPhotoCoordinator
import persona.spacepro.state.SpatialSwarmBoardModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.HubWebPinState
import persona.spacepro.ui.SpatialMarkdownBlock
import persona.spacepro.ui.SpatialMarkdownParser
import persona.spacepro.ui.WebViewBootstrapHandoff
import persona.spacepro.ui.resolveInitialPinnedHubTlsState
import java.io.File
import java.security.MessageDigest
import java.util.Base64
import java.util.Collections
import java.util.concurrent.Callable
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger
import javax.crypto.KeyGenerator

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave28CoordinatorAndSecurityInvariantsTest {

    // -------------------------------------------------------------------------
    // Suite A: Wave 25/26 ma-review regression invariants
    // -------------------------------------------------------------------------

    @Test
    fun markdownOversizedTableDrainsRemainingPipeRowsWithoutSpillingIntoParagraph() {
        SpatialMarkdownParser.clearCachesForTest()
        val sb = StringBuilder()
        sb.append("| Col1 | Col2 | Col3 | Col4 |\n")
        sb.append("| --- | --- | --- | --- |\n")
        // 4 cols -> MAX_TABLE_ROWS = 120 cap; emit 160 rows so 40 rows exceed budget and must be drained.
        for (r in 1..160) {
            sb.append("| r").append(r).append("a | r").append(r).append("b | r").append(r).append("c | r").append(r).append("d |\n")
        }
        sb.append("\nTrailing real paragraph after oversized table.\n")

        val blocks = SpatialMarkdownParser.parse(sb.toString())
        assertEquals(2, blocks.size)
        val table = blocks[0] as SpatialMarkdownBlock.Table
        assertEquals(4, table.headers.size)
        assertEquals(SpatialMarkdownParser.maxTableBodyRowsFor(4), table.rows.size)
        assertEquals("r1a", table.rows.first().first())
        assertEquals("r120a", table.rows.last().first())
        val trailing = blocks[1] as SpatialMarkdownBlock.Paragraph
        assertEquals("Trailing real paragraph after oversized table.", trailing.text)

        // Wide table hitting MAX_TABLE_CELLS (10 cols -> (1000-10)/10 = 99 < 120) immediately followed by a fence.
        val sbFence = StringBuilder()
        sbFence.append("| C1 | C2 | C3 | C4 | C5 | C6 | C7 | C8 | C9 | C10 |\n")
        sbFence.append("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
        for (r in 1..130) {
            sbFence.append("| v").append(r).append(" | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 |\n")
        }
        sbFence.append("```kotlin\nval kept = 1\n```\n")
        val fencedBlocks = SpatialMarkdownParser.parse(sbFence.toString())
        assertEquals(2, fencedBlocks.size)
        assertTrue(fencedBlocks[0] is SpatialMarkdownBlock.Table)
        val wideTable = fencedBlocks[0] as SpatialMarkdownBlock.Table
        assertEquals(SpatialMarkdownParser.maxTableBodyRowsFor(wideTable.headers.size), wideTable.rows.size)
        val codeBlock = fencedBlocks[1] as SpatialMarkdownBlock.CodeBlock
        assertEquals("kotlin", codeBlock.language)
        assertEquals("val kept = 1", codeBlock.code)
    }

    @Test
    fun reconnectHubTriggersLiveSystemNetworkRefreshEvenWhenCallbackUnregistered() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val controller = SpatialAppController()
        controller.networkRefreshDispatcherForTest = dispatcher
        val delivered = mutableListOf<HubNetwork>()
        controller.networkUpdateSinkForTest = { delivered += it }

        val offline = HubNetwork(id = "offline", available = false, transport = HubNetworkTransport.Other)
        val recoveredWifi = HubNetwork(id = "wifi-99", available = true, transport = HubNetworkTransport.Wifi)
        var snapshot = offline
        controller.networkSnapshotProviderForTest = SpatialNetworkSnapshotProvider { _, _, _ -> snapshot }

        // Simulate callback registration failure leaving the cached network stuck offline.
        controller.setSystemNetworkCallbackRegistered(false)
        controller.refreshSystemNetwork()
        runCurrent()
        assertEquals(offline, controller.lastKnownNetworkForTest())

        // Network recovers on the OS, and user taps manual Reconnect -> reconnectHub() refreshes network.
        snapshot = recoveredWifi
        controller.reconnectHub()
        runCurrent()
        assertEquals(recoveredWifi, controller.lastKnownNetworkForTest())
        assertEquals(listOf(offline, recoveredWifi), delivered)
    }

    // -------------------------------------------------------------------------
    // Suite B: SpatialApprovalAndReviewCoordinator invariants
    // -------------------------------------------------------------------------

    @Test
    fun approvalAndReviewCoordinatorEnforcesGenerationFencesSeqCoalescingStubBlocksAndTeardown() = runTest {
        val lock = Any()
        val key = SessionKey("mac-1", "sess-1")
        val stubKey = SessionKey("mac-1", "swarm-worker-1")
        val state = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(
                    Session(machineId = "mac-1", sessionId = "sess-1", title = "Real", assistant = false, state = "idle"),
                    Session(
                        machineId = "mac-1",
                        sessionId = "swarm-worker-1",
                        title = "Swarm Stub",
                        assistant = false,
                        state = "working",
                        sourceKind = SpatialSwarmBoardModel.READ_ONLY_SWARM_STUB_SOURCE_KIND,
                    ),
                ),
            ),
        )
        var currentGen = 1L
        val firstRefreshGate = CompletableDeferred<SessionReviewStateResponse>()
        val secondRefreshGate = CompletableDeferred<SessionReviewStateResponse>()
        val startGate = CompletableDeferred<SessionReviewStartResponse>()
        val resolveGate = CompletableDeferred<ResolveOutcome>()
        var failNextResolveWithGone = false
        val refreshedInteractionsAfterGone = listOf(
            Interaction(id = "int-remaining", machineId = "mac-1", sessionId = "sess-1", kind = "approval"),
        )
        val refreshCalls = AtomicInteger(0)
        val startCalls = AtomicInteger(0)
        val resolveCalls = AtomicInteger(0)
        val resolvedCallbacks = AtomicInteger(0)
        val fakeReviewApi = object : ReviewApi {
            override suspend fun getSessionReviewState(machine: String, session: String): SessionReviewStateResponse {
                return if (refreshCalls.incrementAndGet() == 1) firstRefreshGate.await() else secondRefreshGate.await()
            }

            override suspend fun startSessionReview(
                machine: String,
                session: String,
                request: SessionReviewRequest,
            ): SessionReviewStartResponse {
                startCalls.incrementAndGet()
                return startGate.await()
            }

            override suspend fun getSecondOpinionStatus(manager: String?): SecondOpinionStatus =
                SecondOpinionStatus(configured = true, provider = "test", model = "m1")

            override suspend fun requestSecondOpinion(
                request: SecondOpinionRequest,
                manager: String?,
            ): SecondOpinionResponse = error("unused")
        }
        val fakeTransport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse()
            override suspend fun interactions(): List<Interaction> = refreshedInteractionsAfterGone
            override suspend fun resolve(id: String, resolution: Resolution) {}
            override suspend fun resolveOccurrence(
                interaction: Interaction,
                resolution: Resolution,
                handoffCard: Boolean,
            ): ResolveOutcome {
                resolveCalls.incrementAndGet()
                if (failNextResolveWithGone) throw InteractionGoneException("expired")
                return resolveGate.await()
            }
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = error("unused")
        }

        val hubScope = HubScope("hub-1", "gen-1")
        val coordinator = SpatialApprovalAndReviewCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = this,
            currentGenLocked = { currentGen },
            activeScopeLocked = { this },
            activeHubScopeLocked = { hubScope },
            activeChatTransportLocked = { fakeTransport },
            activeReviewApiLocked = { fakeReviewApi },
            onInteractionResolved = { _, _, _, _, _, _ -> resolvedCallbacks.incrementAndGet() },
        )

        // 1) Stale expectedHubGen and read-only swarm stubs are blocked completely.
        coordinator.openSessionReviewPicker(key, expectedHubGen = 999L)
        coordinator.refreshSessionReview(stubKey, expectedHubGen = 1L)
        coordinator.startSessionReview(stubKey, expectedHubGen = 1L)
        coordinator.resolveInteraction(
            Interaction(id = "int-stub", machineId = "mac-1", sessionId = "swarm-worker-1", kind = "permission"),
            AnswerAction.Allow,
            expectedHubGen = 1L,
        )
        runCurrent()
        assertNull(state.value.sessionReviews[key])
        assertNull(state.value.sessionReviews[stubKey])
        assertEquals(0, refreshCalls.get())
        assertEquals(0, startCalls.get())
        assertEquals(0, resolveCalls.get())

        // 2) Overlapping refreshes: newer seq supersedes older in-flight response.
        coordinator.refreshSessionReview(key, expectedHubGen = 1L)
        runCurrent()
        coordinator.refreshSessionReview(key, expectedHubGen = 1L)
        runCurrent()
        assertEquals(2, refreshCalls.get())
        assertTrue(state.value.sessionReviews[key]?.loading == true)

        val newerResp = SessionReviewStateResponse(running = true, hasChanges = true)
        secondRefreshGate.complete(newerResp)
        runCurrent()
        assertEquals(newerResp, state.value.sessionReviews[key]?.status)
        assertFalse(state.value.sessionReviews[key]?.loading == true)

        // Completing the superseded first gate must NOT clobber the newer state.
        firstRefreshGate.complete(SessionReviewStateResponse(running = false, hasChanges = false))
        runCurrent()
        assertEquals(newerResp, state.value.sessionReviews[key]?.status)

        // 3) resolveInteraction tracks in-flight occurrenceKey, suppresses receipt when advanceReceiptSeqLocked() runs, and clears in finally.
        val approval = Interaction(id = "int-1", machineId = "mac-1", sessionId = "sess-1", kind = "permission")
        val resolveKey = SessionReviewPresentation.occurrenceKey(approval)
        coordinator.resolveInteraction(approval, AnswerAction.Allow, expectedHubGen = 1L)
        runCurrent()
        assertTrue(resolveKey in state.value.resolvingInteractionIds)
        synchronized(lock) { coordinator.advanceReceiptSeqLocked() }
        resolveGate.complete(ResolveOutcome(already = false, status = "resolved"))
        runCurrent()
        assertFalse(resolveKey in state.value.resolvingInteractionIds)
        assertNull("Stale receipt after advanceReceiptSeqLocked must not revive", state.value.approvalReceipt)
        assertEquals(1, resolvedCallbacks.get())

        // 4) 410 InteractionGoneException refreshes pendingInteractions from hub and clears resolvingInteractionIds.
        failNextResolveWithGone = true
        val goneApproval = Interaction(id = "int-gone", machineId = "mac-1", sessionId = "sess-1", kind = "permission")
        coordinator.resolveInteraction(goneApproval, AnswerAction.Allow, expectedHubGen = 1L)
        runCurrent()
        assertTrue(state.value.resolvingInteractionIds.isEmpty())
        assertEquals(refreshedInteractionsAfterGone, state.value.pendingInteractions)

        // 5) Duplicate in-flight startSessionReview is deduplicated per sessionKey.
        coordinator.startSessionReview(key, expectedHubGen = 1L)
        coordinator.startSessionReview(key, expectedHubGen = 1L)
        runCurrent()
        assertEquals(1, startCalls.get())
        assertTrue(state.value.sessionReviews[key]?.starting == true)

        // 6) Teardown bumps generation & clears in-flight state so late start completion cannot apply.
        synchronized(lock) {
            currentGen = 2L
            coordinator.clearForTeardownLocked()
        }
        startGate.complete(SessionReviewStartResponse(running = true, startedAt = "2026-12-20T00:00:00Z"))
        runCurrent()
        assertTrue(state.value.sessionReviews[key]?.starting == true)
        assertEquals(1, startCalls.get())
    }

    // -------------------------------------------------------------------------
    // Suite C: SpatialParityCoordinator invariants
    // -------------------------------------------------------------------------

    @Test
    fun parityCoordinatorTracksDashboardObjectIdentitiesPerGenerationBoundsRingAndCancelsOnClear() = runTest {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState())
        var currentGen = 1L
        val threadGate = CompletableDeferred<JsonObject>()
        val fakeInboxTransport = object : InboxAssistantTransport {
            override val scope: String = "hub-1/gen-1"
            override suspend fun inbox(): JsonObject = buildJsonObject {}
            override suspend fun setDone(itemId: String, done: Boolean): JsonObject = buildJsonObject {}
            override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = buildJsonObject {}
            override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = threadGate.await()
            override suspend fun assistant(): JsonObject = buildJsonObject {}
            override suspend fun createConversation(main: Boolean): JsonObject = buildJsonObject {}
            override suspend fun pins(): JsonObject = buildJsonObject {}
            override suspend fun mutes(): JsonObject = buildJsonObject {}
            override suspend fun media(ref: String): ByteArray = ByteArray(0)
            override suspend fun item(itemId: String): JsonObject = threadGate.await()
        }
        val coordinator = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = this,
            currentGenLocked = { currentGen },
            activeScopeLocked = { this },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { fakeInboxTransport },
            activeTasksApiLocked = { null },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == currentGen },
            isCurrentLiveConnection = { _, _ -> false },
            onSelectAssistantSession = { _, _, _ -> },
        )

        // 9 distinct instances exceed MAX_SEEN_CACHE_INSTANCES_PER_MACHINE (8) -> evicts ring[0].
        val metrics = List(9) { MachineMetrics(machineId = "mac-1", online = true) }

        synchronized(lock) {
            // Feed first 8 distinct instances -> each classified freshly decoded; immediate repeat is not fresh.
            for (i in 0 until 8) {
                assertEquals(
                    "Instance $i should be freshly decoded",
                    setOf("mac-1"),
                    coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[i])),
                )
                assertTrue(
                    "Repeated instance $i should be recognized as cached",
                    coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[i])).isEmpty(),
                )
            }
            // Resetting HTTP cache preserves observed-instance identity tracking within the same generation.
            coordinator.resetMetricsHttpCacheLocked()
            assertTrue(
                coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[0])).isEmpty(),
            )
            // 9th distinct instance evicts metrics[0] while keeping metrics[1..8] in the 8-entry ring.
            assertEquals(
                setOf("mac-1"),
                coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[8])),
            )
            assertTrue(
                "metrics[1] must still be retained in the 8-slot ring",
                coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[1])).isEmpty(),
            )
            assertTrue(
                "metrics[8] must be retained in the 8-slot ring",
                coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[8])).isEmpty(),
            )
            assertEquals(
                "metrics[0] must have been evicted by the 8-entry ring bound",
                setOf("mac-1"),
                coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 1L, mapOf("mac-1" to metrics[0])),
            )
            // Hub generation rollover clears seen-instance tracking so reconnect starts fresh.
            currentGen = 2L
            assertEquals(
                setOf("mac-1"),
                coordinator.classifyAndRecordDashboardFetchLocked(hubGen = 2L, mapOf("mac-1" to metrics[8])),
            )
        }

        // clearLocked() cancels in-flight inbox thread loads so late responses never mutate state.
        coordinator.loadInboxThread("item-1")
        runCurrent()
        assertTrue(state.value.inboxThreads["item-1"]?.loading == true)
        synchronized(lock) { coordinator.clearLocked() }
        threadGate.complete(
            buildJsonObject {
                put(
                    "messages",
                    buildJsonArray {
                        add(
                            buildJsonObject {
                                put("id", "m-stale")
                                put("sender", "Alice")
                                put("text", "Must not apply after clearLocked")
                            },
                        )
                    },
                )
            },
        )
        runCurrent()
        assertTrue(
            "Late response after clearLocked() must not populate messages",
            state.value.inboxThreads["item-1"]?.messages.orEmpty().isEmpty(),
        )
        assertTrue(state.value.inboxThreads["item-1"]?.loading == true)
    }

    // -------------------------------------------------------------------------
    // Suite D: SpatialPhotoCoordinator invariants
    // -------------------------------------------------------------------------

    @Test
    fun photoCoordinatorEnforcesFencesCapacityDemoBlockHubScopeIsolationAndFileCleanup() = runTest {
        val lock = Any()
        val key = SessionKey("mac-1", "chat-1")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(
                    hubAddress = "https://hub.example.test",
                    hubId = "hub-1",
                    connectionState = ConnectionState.Online,
                ),
            ),
        )
        var currentGen = 1L
        var hubScope: HubScope? = HubScope("hub-1", "gen-1")
        val uploadedNames = mutableListOf<String>()
        var failUploadWith: Exception? = null
        val fakeComposer = object : ChatComposerService {
            override val deliveries: StateFlow<Map<String, ComposerDelivery>> = MutableStateFlow(emptyMap())
            override suspend fun upload(session: SessionKey, name: String, file: File): String {
                failUploadWith?.let { throw it }
                uploadedNames += name
                return "att-${uploadedNames.size}"
            }

            override suspend fun interrupt(session: SessionKey) {}
            override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): ComposerDelivery =
                error("unused")
        }
        var activeComposer: ChatComposerService? = fakeComposer
        val imageLimits = ImageLimitsTable(perMessage = 2)

        val coordinator = SpatialPhotoCoordinator(
            state = state,
            defaultScope = this,
            activeScopeProvider = { this },
            activeHubScopeProvider = { hubScope },
            activeComposerProvider = { activeComposer },
            activeImageLimitsProvider = { imageLimits },
            hubStorageLock = lock,
            currentGenLocked = { currentGen },
        )

        // 1) Stale hub generation blocks capture.
        assertNull(coordinator.beginPhotoCapture(key, expectedHubGen = 99L))

        // 2) Other dictation owner lock blocks capture.
        state.value = state.value.copy(
            activeDictationSessionKey = key,
            activeDictationOwner = SpatialDictationOwner.DetachedAgent,
        )
        assertNull(
            coordinator.beginPhotoCapture(
                key,
                expectedHubGen = 1L,
                expectedDictationOwner = SpatialDictationOwner.Cockpit,
            ),
        )
        state.value = state.value.copy(activeDictationSessionKey = null, activeDictationOwner = null)

        // 3) Demo mode blocks capture and surfaces PhotoFailure.DemoMode.
        state.value = state.value.copy(workspaceMode = WorkspaceMode.Demo)
        assertNull(coordinator.beginPhotoCapture(key, expectedHubGen = 1L))
        assertEquals(PhotoFailure.DemoMode, state.value.photoNotice)

        // 4) Missing composer blocks capture and surfaces PhotoFailure.Offline.
        state.value = state.value.copy(
            workspaceMode = WorkspaceMode.Live("https://hub.example.test", "hub-1", ConnectionState.Online),
            photoNotice = null,
        )
        activeComposer = null
        assertNull(coordinator.beginPhotoCapture(key, expectedHubGen = 1L))
        assertEquals(PhotoFailure.Offline, state.value.photoNotice)
        activeComposer = fakeComposer

        // 5) Capacity bound (MAX_PHOTOS_PER_MESSAGE = 1) accounts for BOTH sendingPhotos AND pendingPhotos.
        state.value = state.value.copy(
            sendingPhotos = mapOf(
                key to listOf(
                    PendingPhoto(id = "sending-1", localPath = "/tmp/s1.jpg", name = "s1.jpg", state = PhotoState.Ready("att-existing")),
                ),
            ),
        )
        assertNull("In-flight sending photo must occupy the 1-photo composer slot", coordinator.beginPhotoCapture(key, expectedHubGen = 1L))
        state.value = state.value.copy(sendingPhotos = emptyMap())
        val photoId1 = coordinator.beginPhotoCapture(key, expectedHubGen = 1L)
        assertNotNull(photoId1)
        // Pending capture now fills the 1-photo slot -> second concurrent attempt rejected.
        assertNull(coordinator.beginPhotoCapture(key, expectedHubGen = 1L))

        // 6) Unmatched capture deletes raw file and surfaces CaptureFailed.
        val orphanFile = File.createTempFile("wave28-orphan", ".jpg").apply { writeText("raw") }
        assertTrue(orphanFile.exists())
        coordinator.onPhotoCaptured(key, "non-existent-photo-id", orphanFile)
        assertFalse("Orphan capture file must be deleted", orphanFile.exists())
        assertEquals(PhotoFailure.CaptureFailed, state.value.photoNotice)

        // 7) Hub scope change mid-staging deletes staged file and NEVER uploads to the new hub.
        val stageGate = CompletableDeferred<File>()
        val rawFile = File.createTempFile("wave28-raw", ".jpg").apply { writeText("raw") }
        val stagedFile = File.createTempFile("wave28-staged", ".jpg").apply { writeText("staged") }
        coordinator.photoStager = { _, _ -> stageGate.await() }
        coordinator.onPhotoCaptured(key, photoId1!!, rawFile)
        runCurrent()
        // Switch hubScope before staging finishes.
        hubScope = HubScope("hub-2", "gen-2")
        stageGate.complete(stagedFile)
        runCurrent()
        assertFalse("Staged file from departed hub must be deleted", stagedFile.exists())
        assertTrue("Departed hub photo must never upload to replacement hub", uploadedNames.isEmpty())
        rawFile.delete()

        // 8) Retryable upload failure retains staged file so Retry can re-upload.
        val retryableStaged = File.createTempFile("wave28-retry", ".jpg").apply { writeText("staged") }
        val photoId2 = "photo-retry-2"
        state.value = state.value.copy(
            sendingPhotos = emptyMap(),
            pendingPhotos = mapOf(
                key to listOf(
                    PendingPhoto(id = photoId2, localPath = retryableStaged.absolutePath, name = "$photoId2.jpg", state = PhotoState.Uploading),
                ),
            ),
        )
        failUploadWith = ComposerOperationException(CoreText.of(CoreText.Key.ComposerUploadOffline))
        coordinator.uploadStagedPhoto(key, photoId2, retryableStaged)
        assertTrue("Retryable failure must retain staged file for retry", retryableStaged.exists())
        val tileAfterFail = state.value.pendingPhotos[key]?.firstOrNull { it.id == photoId2 }
        assertTrue(tileAfterFail?.state is PhotoState.Failed)
        retryableStaged.delete()
    }

    // -------------------------------------------------------------------------
    // Suite E: Security boundaries (WebViewBootstrapHandoff, PinnedHubTlsGate,
    //          HubTlsPin, SecureHubStore, & Cross-Coordinator ShareRedact)
    // -------------------------------------------------------------------------

    @Test
    fun webViewBootstrapHandoffPinnedTlsGateAndHubTlsPinFailClosedUnderAdversarialInputs() {
        val hubUrl = "https://hub.example.test:8443"
        val targetUrl = HubScreenPage.url(hubUrl, "mac-studio", "Mac Studio", reload = 2)
        val secretToken = "devtok_super_secret_wave28_value"
        val session = HubWebViewAuth.WebViewAuthSession(token = secretToken, tokenId = "tok-1", isDedicatedWebToken = true)

        // Screen URL must never contain credentials and encodes reload param properly.
        assertFalse(targetUrl.contains(secretToken))
        assertTrue(targetUrl.startsWith("$hubUrl/screen/mac-studio?reload=2#"))

        // Bootstrap URL enforces transport, nonce syntax, and rejects query/fragment injection.
        assertNull(HubScreenPage.bootstrapUrl("http://public.example.test", "validNonce1234"))
        assertNull(HubScreenPage.bootstrapUrl("$hubUrl?evil=1", "validNonce1234"))
        assertNull(HubScreenPage.bootstrapUrl("$hubUrl#frag", "validNonce1234"))
        assertNull(HubScreenPage.bootstrapUrl(hubUrl, "short"))
        assertNull(HubScreenPage.bootstrapUrl(hubUrl, "../escape1234"))
        assertNotNull(HubScreenPage.bootstrapUrl("http://127.0.0.1:8443", "validNonce1234"))
        assertNotNull(HubScreenPage.bootstrapUrl("http://[::1]:8443", "validNonce1234"))

        // Same-origin checks canonicalize default ports and reject cross-scheme/cross-port/cross-host.
        assertTrue(HubScreenPage.isSameHubOrigin("https://hub.example.test:443/screen/m1", "https://hub.example.test"))
        assertFalse(HubScreenPage.isSameHubOrigin("http://hub.example.test/screen/m1", "https://hub.example.test"))
        assertFalse(HubScreenPage.isSameHubOrigin("https://hub.example.test:9443/screen/m1", hubUrl))
        assertFalse(HubScreenPage.isSameHubOrigin("https://evil.example.test:8443/screen/m1", hubUrl))

        // WebViewBootstrapHandoff refuses cross-origin targets.
        assertNull(WebViewBootstrapHandoff.create(hubUrl, "https://evil.example.test:8443/screen/m1", session))
        val handoff = WebViewBootstrapHandoff.create(hubUrl, targetUrl, session)
        assertNotNull(handoff)
        assertFalse("Bootstrap URL must never leak bearer token", handoff!!.bootstrapUrl.contains(secretToken))

        // Non-main-frame, POST, wrong URL, and mismatched allowed origin are all rejected without consuming nonce.
        assertNull(handoff.consumeBootstrapHtml(isForMainFrame = false, method = "GET", requestedUrl = handoff.bootstrapUrl, allowedHubUrl = hubUrl))
        assertNull(handoff.consumeBootstrapHtml(isForMainFrame = true, method = "POST", requestedUrl = handoff.bootstrapUrl, allowedHubUrl = hubUrl))
        assertNull(handoff.consumeBootstrapHtml(isForMainFrame = true, method = "GET", requestedUrl = "$hubUrl/other", allowedHubUrl = hubUrl))
        assertNull(handoff.consumeBootstrapHtml(isForMainFrame = true, method = "GET", requestedUrl = handoff.bootstrapUrl, allowedHubUrl = "https://other.example.test:8443"))

        // Concurrent replay attack: exactly ONE thread consumes the one-shot bootstrap HTML; all replays get null.
        val threads = 8
        val pool = Executors.newFixedThreadPool(threads)
        val startLatch = CountDownLatch(1)
        try {
            val futures = (1..threads).map {
                pool.submit(
                    Callable {
                        startLatch.await()
                        handoff.consumeBootstrapHtml(
                            isForMainFrame = true,
                            method = "GET",
                            requestedUrl = handoff.bootstrapUrl,
                            allowedHubUrl = hubUrl,
                        )
                    },
                )
            }
            startLatch.countDown()
            val results = futures.map { it.get() }
            val successes = results.filterNotNull()
            assertEquals("One-shot bootstrap must succeed exactly once under concurrency", 1, successes.size)
            val html = successes.first()
            assertTrue(html.contains("window.location.replace("))
            assertTrue(html.contains("/screen/mac-studio?reload=2"))
            assertTrue(html.contains(secretToken))
            // Subsequent replay also returns null.
            assertNull(handoff.consumeBootstrapHtml(isForMainFrame = true, method = "GET", requestedUrl = handoff.bootstrapUrl, allowedHubUrl = hubUrl))
        } finally {
            pool.shutdownNow()
        }

        // PinnedHubTlsGate initial state policy (including leading-whitespace HTTPS URL hardening!).
        val spki = "simulated-spki-public-key-bytes-wave28".toByteArray()
        val digest = MessageDigest.getInstance("SHA-256").digest(spki)
        val validPin = Base64.getUrlEncoder().withoutPadding().encodeToString(digest)
        assertEquals(
            HubWebPinState.Failed to null,
            resolveInitialPinnedHubTlsState("http://public.example.test", validPin, systemTrusted = false),
        )
        assertEquals(
            HubWebPinState.Checking to validPin,
            resolveInitialPinnedHubTlsState("https://hub.example.test", validPin, systemTrusted = false),
        )
        assertEquals(
            HubWebPinState.Checking to validPin,
            resolveInitialPinnedHubTlsState("  https://hub.example.test  ", " $validPin ", systemTrusted = false),
        )
        assertEquals(
            HubWebPinState.Verified to null,
            resolveInitialPinnedHubTlsState("https://hub.example.test", validPin, systemTrusted = true),
        )
        assertEquals(
            HubWebPinState.Verified to null,
            resolveInitialPinnedHubTlsState("http://127.0.0.1:8443", validPin, systemTrusted = false),
        )

        // HubTlsPin SPKI constant-time matching & preflight fail-closed checks.
        assertTrue(HubTlsPin.matchesSpki(spki, validPin))
        assertTrue(HubTlsPin.matchesSpki(spki, "  $validPin  "))
        val flippedDigest = digest.copyOf().apply { this[0] = (this[0].toInt() xor 0x01).toByte() }
        val wrongPin = Base64.getUrlEncoder().withoutPadding().encodeToString(flippedDigest)
        assertFalse(HubTlsPin.matchesSpki(spki, wrongPin))
        assertFalse(HubTlsPin.matchesSpki(spki, null))
        assertFalse(HubTlsPin.matchesSpki(spki, ""))
        assertFalse(HubTlsPin.matchesSpki(spki, Base64.getUrlEncoder().withoutPadding().encodeToString(ByteArray(16))))
        assertFalse(HubTlsPin.matchesSpki(spki, "not!!valid!!base64"))
        assertFalse(HubTlsPin.verifyPinnedHubTls("http://hub.example.test", validPin, timeoutMs = 100))
        assertFalse(HubTlsPin.verifyPinnedHubTls("not-a-uri://[broken", validPin, timeoutMs = 100))
    }

    @Test
    fun secureHubStoreCryptoRedactsToStringRejectsTamperingAndDropsUnmigratableLegacyPlaintext() {
        val secretToken = "hub_tok_sensitive_987654321"
        val hub = SecureHubStore.StoredHub(
            hubId = "hub-alpha",
            address = "https://hub.example.test",
            token = secretToken,
            fingerprint = "pin-abc",
            deviceId = "dev-1",
            candidates = listOf("https://hub.example.test"),
            systemOrigins = setOf("hub.example.test:443"),
        )
        assertFalse("StoredHub.toString must never leak raw bearer token", hub.toString().contains(secretToken))
        assertTrue(hub.toString().contains("token=<redacted>"))

        // Real AES-256-GCM encryption/decryption round-trip, unique IVs, and authentication tag verification.
        val keyGen = KeyGenerator.getInstance("AES").apply { init(256) }
        val key1 = keyGen.generateKey()
        val key2 = keyGen.generateKey()
        val enc1 = SecureHubStore.encryptWithKey(secretToken, key1)
        val enc2 = SecureHubStore.encryptWithKey(secretToken, key1)
        assertNotNull(enc1)
        assertNotNull(enc2)
        assertNotEquals("GCM must use a fresh random IV per encryption", enc1, enc2)
        assertEquals(secretToken, SecureHubStore.decryptWithKey(enc1!!, key1))
        assertEquals(secretToken, SecureHubStore.decryptWithKey(enc2!!, key1))

        // Wrong key, tampered ciphertext, truncated bytes, and invalid Base64 all fail closed (null).
        assertNull(SecureHubStore.decryptWithKey(enc1, key2))
        val rawBytes = Base64.getDecoder().decode(enc1)
        rawBytes[rawBytes.lastIndex] = (rawBytes[rawBytes.lastIndex].toInt() xor 0xFF).toByte()
        assertNull(SecureHubStore.decryptWithKey(Base64.getEncoder().encodeToString(rawBytes), key1))
        assertNull(SecureHubStore.decryptWithKey(Base64.getEncoder().encodeToString(ByteArray(12)), key1))
        assertNull(SecureHubStore.decryptWithKey("!!!not-base64!!!", key1))

        // SharedPreferences fail-closed legacy plaintext drop when AndroidKeyStore is unavailable (JVM).
        val ctx = InMemoryPrefsContext()
        val prefs = ctx.getSharedPreferences("persona_spacepro_hub", Context.MODE_PRIVATE)
        prefs.edit()
            .putString("hub_id", "hub-legacy")
            .putString("address", "https://hub.example.test")
            .putString("token", "legacy_plaintext_secret")
            .apply()
        assertTrue(SecureHubStore.hasStoredHub(ctx))
        // Migration fails because AndroidKeyStore doesn't exist on JVM -> MUST drop plaintext legacy key!
        assertNull(SecureHubStore.load(ctx))
        assertNull("Unmigratable legacy plaintext token must be scrubbed", prefs.getString("token", null))
        assertFalse(SecureHubStore.hasStoredHub(ctx))

        // Corrupt encrypted token returns null without crashing; clear() wipes bucket.
        prefs.edit()
            .putString("hub_id", "hub-corrupt")
            .putString("address", "https://hub.example.test")
            .putString("token_enc", "corrupt-blob")
            .apply()
        assertTrue(SecureHubStore.hasStoredHub(ctx))
        assertNull(SecureHubStore.load(ctx))
        SecureHubStore.clear(ctx)
        assertFalse(SecureHubStore.hasStoredHub(ctx))
    }

    @Test
    fun crossCoordinatorShareRedactStripsHubCredentialsAcrossKnowledgeCopyAndGitDiffExports() {
        val leakedToken = "devtok_must_not_leak_42"
        val leakedSig = "sig_must_not_leak_99"
        val response = KnowledgeDetailResponse(
            detail = KnowledgeDetail(
                kind = "projects",
                id = "spacepro",
                path = "projects/spacepro",
                summary = "Inspect https://hub.example.test/file?path=a.png&token=$leakedToken&keep=1",
                minutes = RecordingMinutes(
                    markdown = "Download [clip](/api/v1/files/x?sig=$leakedSig&v=2)",
                ),
                points = listOf(
                    TopicPoint(
                        id = "pt-1",
                        kind = "decision",
                        text = "Avoid sharing https://hub.example.test/ws?token=$leakedToken",
                    ),
                ),
            ),
        )
        val copyText = SpatialKnowledgeFilesModel.formatKnowledgeCopyText(response)
        assertFalse("Knowledge copy must redact hub token", copyText.contains(leakedToken))
        assertFalse("Knowledge copy must redact hub sig", copyText.contains(leakedSig))
        assertTrue("Non-sensitive query parameters should be preserved", copyText.contains("keep=1"))

        val rawDiff = """
            +val url = "https://hub.example.test/file?token=$leakedToken&sig=$leakedSig"
            +val tripleBackticks = "```"
        """.trimIndent()
        val fenced = SpatialKnowledgeFilesModel.wrapDiffAsMarkdownFence(rawDiff)
        assertFalse("Wrapped diff must redact hub token", fenced.contains(leakedToken))
        assertFalse("Wrapped diff must redact hub sig", fenced.contains(leakedSig))
        assertTrue("Fence must exceed interior triple backticks", fenced.startsWith("````diff\n"))
        assertTrue(fenced.endsWith("\n````"))

        // ShareRedact preserves non-sensitive text while masking URL userinfo & sensitive query parameters.
        val redacted = ShareRedact.redactPlainText("https://alice:hunter2@hub.example.test/api?api_key=sk_live_secret&ok=true")
        assertFalse(redacted.contains("hunter2"))
        assertFalse(redacted.contains("sk_live_secret"))
        assertTrue(redacted.contains("ok=true"))
    }

    private class InMemoryPrefsContext : ContextWrapper(null) {
        private val buckets = ConcurrentHashMap<String, InMemorySharedPreferences>()
        override fun getApplicationContext(): Context = this
        override fun getSharedPreferences(name: String?, mode: Int): SharedPreferences =
            buckets.computeIfAbsent(name ?: "default") { InMemorySharedPreferences() }
    }

    private class InMemorySharedPreferences : SharedPreferences {
        private val values = ConcurrentHashMap<String, Any>()
        override fun getAll(): MutableMap<String, *> = HashMap(values)
        override fun getString(key: String?, defValue: String?): String? =
            if (key == null) defValue else (values[key] as? String) ?: defValue
        @Suppress("UNCHECKED_CAST")
        override fun getStringSet(key: String?, defValues: MutableSet<String>?): MutableSet<String>? =
            if (key == null) defValues else (values[key] as? Set<String>)?.toMutableSet() ?: defValues
        override fun getInt(key: String?, defValue: Int): Int =
            if (key == null) defValue else (values[key] as? Int) ?: defValue
        override fun getLong(key: String?, defValue: Long): Long =
            if (key == null) defValue else (values[key] as? Long) ?: defValue
        override fun getFloat(key: String?, defValue: Float): Float =
            if (key == null) defValue else (values[key] as? Float) ?: defValue
        override fun getBoolean(key: String?, defValue: Boolean): Boolean =
            if (key == null) defValue else (values[key] as? Boolean) ?: defValue
        override fun contains(key: String?): Boolean = key != null && values.containsKey(key)
        override fun registerOnSharedPreferenceChangeListener(listener: SharedPreferences.OnSharedPreferenceChangeListener?) {}
        override fun unregisterOnSharedPreferenceChangeListener(listener: SharedPreferences.OnSharedPreferenceChangeListener?) {}
        override fun edit(): SharedPreferences.Editor = object : SharedPreferences.Editor {
            private val pending = LinkedHashMap<String, Any?>()
            private var clearFirst = false
            override fun putString(key: String?, value: String?) = apply { if (key != null) pending[key] = value }
            override fun putStringSet(key: String?, values: MutableSet<String>?) = apply {
                if (key != null) pending[key] = values?.let { Collections.unmodifiableSet(HashSet(it)) }
            }
            override fun putInt(key: String?, value: Int) = apply { if (key != null) pending[key] = value }
            override fun putLong(key: String?, value: Long) = apply { if (key != null) pending[key] = value }
            override fun putFloat(key: String?, value: Float) = apply { if (key != null) pending[key] = value }
            override fun putBoolean(key: String?, value: Boolean) = apply { if (key != null) pending[key] = value }
            override fun remove(key: String?) = apply { if (key != null) pending[key] = null }
            override fun clear() = apply { clearFirst = true }
            override fun commit(): Boolean { apply(); return true }
            override fun apply() {
                synchronized(this@InMemorySharedPreferences) {
                    if (clearFirst) values.clear()
                    for ((k, v) in pending) {
                        if (v == null) values.remove(k) else values[k] = v
                    }
                }
            }
        }
    }
}
