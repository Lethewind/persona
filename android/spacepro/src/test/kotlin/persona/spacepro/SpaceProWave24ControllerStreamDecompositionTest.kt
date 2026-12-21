package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.Pong
import persona.core.contracts.Resolution
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.StarredMessagesEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsQuery
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.RemoteScreenCredentials
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialServerEventDispatcher
import persona.spacepro.state.SpatialSessionStreamCoordinator
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import java.util.Base64
import java.util.concurrent.Callable
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

/**
 * Direct unit and concurrency tests for the Wave 24 decomposition of [SpatialAppController] and
 * [SpatialSessionStreamCoordinator]:
 * - [SpatialWorkspaceCoordinator] (desk presets, saved layout capture/clear, periodic Machines refresh)
 * - [SpatialCompanionWindowsCoordinator] (Overview + Remote Screen attach/detach/phase/viewOnly/rollback)
 * - [SpatialServerEventDispatcher] (generation-fenced ServerEvent routing and teardown cancellation)
 * - Canonical lock-ordering stress test (`hubStorageLock -> terminalGridsLock`).
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave24ControllerStreamDecompositionTest {

    @Test
    fun workspaceAndCompanionCoordinatorsPreserveAtomicLayoutAndRemoteScreenLifecycle() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val controller = SpatialAppController(scope = scope)

        val mac = Machine(id = "m1", name = "Studio Mac", online = true)
        val session = Session(machineId = "m1", sessionId = "s1", title = "Build Task", state = "working")
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                machines = listOf(mac),
                sessions = listOf(session),
                remoteScreenCredentials = RemoteScreenCredentials(hubUrl = "https://hub.example", bearerToken = "tok"),
            ),
        )

        // CompanionWindowsCoordinator handles Remote Screen attach/phase/viewOnly/detach through the facade.
        controller.openRemoteScreenWindow(context = null, machine = mac)
        assertEquals("m1", controller.state.value.activeRemoteScreenMachineId)
        assertEquals(true, controller.state.value.remoteScreenTargets["m1"]?.viewOnly)

        controller.toggleRemoteScreenViewOnly("m1")
        assertEquals(false, controller.state.value.remoteScreenTargets["m1"]?.viewOnly)

        val attId = controller.attachRemoteScreenWindow("m1")
        assertNotNull(attId)
        controller.setRemoteScreenPhase("m1", ScreenPhase.Live, attachmentId = attId)
        assertEquals(ScreenPhase.Live, controller.state.value.remoteScreenTargets["m1"]?.phase)
        controller.resetRemoteScreenPhase("m1", attachmentId = attId)
        assertEquals(ScreenPhase.Unknown, controller.state.value.remoteScreenTargets["m1"]?.phase)

        // Overview attach suppresses Machines workbench periodic refresh; detaching Overview re-enables eligibility.
        controller.openHubWebDestination(HubWebDestination.Machines)
        val wbId = controller.attachMachinesWorkbench()
        assertNotNull(wbId)
        val overviewId = controller.attachOverviewWindow()
        assertNotNull(overviewId)
        assertTrue(controller.state.value.overviewWindowOpen)
        assertFalse(controller.workspaceCoordinator.isMachinesPeriodicRefreshEligibleForTest())

        controller.detachOverviewWindow(overviewId)
        assertFalse(controller.state.value.overviewWindowOpen)
        assertTrue(controller.workspaceCoordinator.isMachinesPeriodicRefreshEligibleForTest())
        controller.detachMachinesWorkbench(wbId!!)
        assertFalse(controller.workspaceCoordinator.isMachinesPeriodicRefreshEligibleForTest())

        // WorkspaceCoordinator applies Desk Presets & captures/clears saved desk layout cleanly.
        val plan = controller.applyDeskPreset(context = null, preset = SpatialDeskPresetKind.MultiAgentCommand)
        assertNotNull(plan)
        assertEquals(SpatialDeskPresetKind.MultiAgentCommand, controller.state.value.activeDeskPreset)

        val captured = controller.saveCurrentDeskLayout(context = null)
        assertNotNull(captured)
        assertNotNull(controller.state.value.savedWorkspace)

        controller.clearSavedDeskLayout(context = null)
        assertNull(controller.state.value.savedWorkspace)
        assertNull(controller.state.value.activeDeskPreset)

        // Detaching Remote Screen clears active machine when no other online fallback exists.
        controller.detachRemoteScreenWindow("m1", attachmentId = attId)
        assertNull(controller.state.value.activeRemoteScreenMachineId)
    }

    @Test
    fun serverEventDispatcherRoutesEventsWithGenerationFencingAndCancelsCleanlyOnTeardown() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val runtime = SpatialHubRuntime()
        val key = SessionKey("m1", "s1")
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                optimisticMessages = mapOf(
                    key to listOf(
                        OptimisticMessage(
                            clientMessageId = "cid-1",
                            text = "hello",
                            status = OptimisticStatus.Processing,
                        ),
                    ),
                ),
                mutatingTodoIds = setOf("todo-1"),
                remoteScreenTargets = mapOf("m1" to RemoteScreenTarget(machineId = "m1", machineName = "Old")),
            ),
        )
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 5L
            runtime.hubCoroutineScope = scope
        }

        var helloCount = 0
        var pongCount = 0
        var terminalCount = 0
        var savedPromptsCount = 0
        var starredCount = 0
        var deliveredIds = mutableListOf<String>()
        var cancelledAutoRetryKeys = mutableListOf<SessionKey>()
        var echoedCount = 0
        var liveActivityGens = mutableListOf<Long>()
        val interactionCalls = mutableListOf<Triple<String, Boolean, Boolean>>()

        val eventDispatcher = SpatialServerEventDispatcher(
            runtime = runtime,
            state = state,
            defaultScope = scope,
            onApplyTerminalEvent = { _, _ -> terminalCount++ },
            onApplyTerminalControlEvent = { _, _ -> },
            onEventStreamHello = { _, _ -> helloCount++ },
            onEventStreamPong = { _, _ -> pongCount++ },
            onEnsureTerminalPreview = { _, _, _ -> },
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
            onActiveAssistantChanged = {},
            onSavedPromptsEvent = { _, _ -> savedPromptsCount++ },
            onStarredMessagesEvent = { _, _ -> starredCount++ },
            onHubUpdateEvent = { _, _, _ -> },
            onReconcileSessionsLocked = { _, _, _ -> emptyList() },
            onVisibilityChanged = {},
            onLiveSessionActivity = { gen -> liveActivityGens.add(gen) },
            onMessageDeliveredOrKeptLocked = { _, cid -> deliveredIds.add(cid) },
            onFindPromotedStubTerminalsLocked = { emptyList() },
            onCloseSubwindowIfInspecting = { _, _ -> },
            onCancelItemsAutoRetryLocked = { k -> cancelledAutoRetryKeys.add(k) },
            onReconcileEchoedItemsLocked = { _, _ -> echoedCount++ },
            onUpdatePendingInteraction = { id, replacement, _, _, _, _, reloadResolvedSession ->
                interactionCalls.add(Triple(id, replacement != null, reloadResolvedSession))
            },
        )

        // Stale hub generation MUST be dropped silently.
        eventDispatcher.applyServerEventForTest(
            MachinesEvent(listOf(Machine(id = "m1", name = "Stale", online = true))),
            expectedHubGen = 4L,
        )
        assertEquals("Old", state.value.remoteScreenTargets["m1"]?.machineName)

        // Current generation events route cleanly.
        eventDispatcher.applyServerEventForTest(
            MachinesEvent(listOf(Machine(id = "m1", name = "Fresh Mac", online = true))),
            expectedHubGen = 5L,
        )
        assertEquals("Fresh Mac", state.value.remoteScreenTargets["m1"]?.machineName)

        val sessionRow = Session(machineId = "m1", sessionId = "s1", title = "Updated", state = "idle")
        eventDispatcher.applyServerEventForTest(SessionsEvent("m1", listOf(sessionRow)), expectedHubGen = 5L)
        assertEquals(1, state.value.sessions.size)
        eventDispatcher.applyServerEventForTest(SessionRowEvent(sessionRow.copy(title = "Row Updated")), expectedHubGen = 5L)
        assertEquals("Row Updated", state.value.sessions.first().title)

        eventDispatcher.applyServerEventForTest(
            ItemsEvent(
                machineId = "m1",
                sessionId = "s1",
                items = listOf(Item(id = "item-1", seq = 1, kind = "text", text = "hi")),
                backlog = true,
                fallback = false,
            ),
            expectedHubGen = 5L,
        )
        assertEquals(listOf(key), cancelledAutoRetryKeys)
        assertEquals(1, echoedCount)
        assertEquals(true, state.value.itemsLoadBySession[key]?.anchored)

        eventDispatcher.applyServerEventForTest(
            MessageSendStateEvent(
                machineId = "m1",
                sessionId = "s1",
                clientMessageId = "cid-1",
                state = "delivered",
                at = "2026-12-19T18:00:00Z",
            ),
            expectedHubGen = 5L,
        )
        assertEquals(listOf("cid-1"), deliveredIds)
        assertEquals(OptimisticStatus.Delivered, state.value.optimisticMessages[key]?.firstOrNull()?.status)

        eventDispatcher.applyServerEventForTest(
            TodoSendStateEvent(
                todoId = "todo-1",
                clientOpId = "op-1",
                state = "processing",
                at = "2026-12-19T18:00:01Z",
            ),
            expectedHubGen = 5L,
        )
        assertTrue("todo-1" in state.value.mutatingTodoIds)
        eventDispatcher.applyServerEventForTest(
            TodoSendStateEvent(
                todoId = "todo-1",
                clientOpId = "op-1",
                state = "delivered",
                at = "2026-12-19T18:00:02Z",
            ),
            expectedHubGen = 5L,
        )
        assertFalse("todo-1" in state.value.mutatingTodoIds)

        eventDispatcher.applyServerEventForTest(
            InteractionEvent(
                Interaction(id = "int-replay", machineId = "m1", sessionId = "s1", kind = "approval"),
            ),
            expectedHubGen = 5L,
        )
        eventDispatcher.applyServerEventForTest(
            InteractionResolvedEvent(id = "int-replay"),
            expectedHubGen = 5L,
        )
        eventDispatcher.applyServerEventForTest(
            InteractionReansweredEvent(id = "int-1"),
            expectedHubGen = 5L,
        )
        eventDispatcher.applyServerEventForTest(Hello(serverVersion = "1.0.0", hubId = "hub-1"), expectedHubGen = 5L)
        eventDispatcher.applyServerEventForTest(Pong(id = "p-1"), expectedHubGen = 5L)
        eventDispatcher.applyServerEventForTest(
            TerminalEvent(machineId = "m1", sessionId = "s1", full = true, cols = 80, rows = 24, data = ""),
            expectedHubGen = 5L,
        )
        eventDispatcher.applyServerEventForTest(SavedPromptsEvent(manager = null), expectedHubGen = 5L)
        eventDispatcher.applyServerEventForTest(StarredMessagesEvent(manager = null), expectedHubGen = 5L)

        assertEquals(
            "InteractionEvent and InteractionResolvedEvent must both pass reloadResolvedSession=false",
            listOf(Triple("int-replay", true, false), Triple("int-replay", false, false)),
            interactionCalls,
        )
        assertEquals(1, helloCount)
        assertEquals(1, pongCount)
        assertEquals(1, terminalCount)
        assertEquals(1, savedPromptsCount)
        assertEquals(1, starredCount)
        assertTrue(liveActivityGens.isNotEmpty())

        // Verify active collector + active items auto-retry cancel cleanly on teardown.
        val fakeEvents = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 4)
        val fakeConn = object : HubConnection {
            override val state: StateFlow<ConnectionState> = MutableStateFlow(ConnectionState.Online).asStateFlow()
            override val events: SharedFlow<ServerEvent> = fakeEvents.asSharedFlow()
            override fun reconnect() = Unit
            override fun send(message: kotlinx.serialization.json.JsonObject): Boolean = true
        }
        open class StubChatTransport : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = emptyList()
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = ItemsResponse(emptyList())
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = Item(id = itemId, seq = 0, kind = "text", text = "")
        }
        val fakeChat = StubChatTransport()
        synchronized(runtime.hubStorageLock) {
            eventDispatcher.attachHubCollectorsLocked(
                connection = fakeConn,
                hubGen = 5L,
                activeScope = scope,
                chatTransport = fakeChat,
                hubScope = HubScope("hub-1", "gen-5"),
            )
        }
        assertEquals("UNDISPATCHED collector must register immediately", 1, fakeEvents.subscriptionCount.value)

        // End-to-end InteractionEvent replay on SpatialSessionStreamCoordinator must trigger 0 /items reloads.
        val itemsFetchCount = AtomicInteger(0)
        val countingChat = object : StubChatTransport() {
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
                itemsFetchCount.incrementAndGet()
                return ItemsResponse(emptyList())
            }
        }
        val streamState = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                sessions = listOf(Session(machineId = "m1", sessionId = "s1", title = "Worker", state = "needs_you")),
                subwindowMode = persona.spacepro.state.SubwindowMode.AgentInspector(key),
            ),
        )
        val streamRuntime = SpatialHubRuntime().apply {
            synchronized(hubStorageLock) {
                lifecycleGen = 5L
                hubCoroutineScope = scope
                activeChatTransport = countingChat
                activeHubScope = HubScope("hub-1", "gen-5")
            }
        }
        val streamCoordinator = SpatialSessionStreamCoordinator(
            runtime = streamRuntime,
            state = streamState,
            defaultScope = scope,
            onSubscribeTerminalAtCurrentSize = { _, _, _ -> false },
            onApplyTerminalEvent = { _, _ -> },
            onEnsureTerminalPreview = { _, _, _ -> },
            onRefreshSessionFiles = {},
            onRefreshSessionReview = {},
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
        )
        val pendingInt = Interaction(id = "int-dup", machineId = "m1", sessionId = "s1", kind = "approval")
        streamCoordinator.applyServerEventForTest(InteractionEvent(pendingInt), expectedHubGen = 5L)
        scope.runCurrent()
        assertEquals(
            "First InteractionEvent must populate pendingInteractions for active consumer session",
            listOf(pendingInt),
            streamState.value.pendingInteractions,
        )
        streamCoordinator.applyServerEventForTest(InteractionEvent(pendingInt), expectedHubGen = 5L)
        scope.advanceUntilIdle()
        assertEquals(
            "Replaying an existing InteractionEvent on an active consumer session must never trigger an extra /items fetch",
            0,
            itemsFetchCount.get(),
        )

        // Attach active collector + active items auto-retry job, then verify teardown cancels both cleanly.
        val failingItemsCalls = AtomicInteger(0)
        val failingChat = object : StubChatTransport() {
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
                failingItemsCalls.incrementAndGet()
                throw java.io.IOException("transient")
            }
        }
        streamCoordinator.itemsAutoRetryDelaysMs = longArrayOf(60_000L)
        synchronized(streamRuntime.hubStorageLock) {
            streamRuntime.activeChatTransport = failingChat
            streamCoordinator.attachHubCollectorsLocked(
                connection = fakeConn,
                hubGen = 5L,
                activeScope = scope,
                chatTransport = failingChat,
                hubScope = HubScope("hub-1", "gen-5"),
            )
        }
        assertEquals(
            "Both standalone dispatcher and streamCoordinator collectors must be subscribed before teardown",
            2,
            fakeEvents.subscriptionCount.value,
        )
        streamCoordinator.loadSessionItems(key, expectedHubGen = 5L)
        scope.runCurrent()
        assertEquals(1, failingItemsCalls.get())
        assertEquals(1, streamCoordinator.activeItemsAutoRetryCountForTest())

        synchronized(runtime.hubStorageLock) {
            eventDispatcher.cancelForTeardownLocked()
        }
        synchronized(streamRuntime.hubStorageLock) {
            streamCoordinator.clearForTeardownLocked()
        }
        assertEquals(
            "Teardown must immediately clear pending items auto-retry jobs",
            0,
            streamCoordinator.activeItemsAutoRetryCountForTest(),
        )
        scope.advanceTimeBy(120_000L)
        scope.advanceUntilIdle()
        assertEquals("Both collectors must stop after teardown cancellation", 0, fakeEvents.subscriptionCount.value)
        assertEquals("Cancelled 60s items auto-retry job must never execute after teardown", 1, failingItemsCalls.get())
        assertEquals(0, streamCoordinator.activeItemsAutoRetryCountForTest())
    }

    @Test
    fun concurrentWorkspaceCompanionAndTerminalTrafficObeysCanonicalLockHierarchyWithoutDeadlock() {
        val controller = SpatialAppController()
        val mac = Machine(id = "m1", name = "Studio", online = true)
        val session = Session(machineId = "m1", sessionId = "s1", title = "Worker", state = "working")
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(mac),
                sessions = listOf(session),
            ),
        )
        val encoded = Base64.getEncoder().encodeToString("lock-hierarchy-ok\r\n".toByteArray())
        val pool = Executors.newFixedThreadPool(3)
        try {
            val tasks = listOf(
                Callable {
                    repeat(150) { frame ->
                        controller.applyTerminalEvent(
                            TerminalEvent(
                                machineId = "m1",
                                sessionId = "s1",
                                full = true,
                                cols = 80,
                                rows = 24,
                                data = encoded,
                            ),
                        )
                        if (frame % 10 == 0) {
                            controller.attachDetachedAgentWindow(session.key)
                            controller.detachAgentWindow(session.key)
                        }
                    }
                },
                Callable {
                    repeat(100) {
                        val att = controller.attachOverviewWindow()
                        if (att != null) controller.detachOverviewWindow(att)
                        val rAtt = controller.attachRemoteScreenWindow("m1")
                        if (rAtt != null) controller.detachRemoteScreenWindow("m1", attachmentId = rAtt)
                    }
                },
                Callable {
                    repeat(80) { step ->
                        val preset = if (step % 2 == 0) SpatialDeskPresetKind.Focus else SpatialDeskPresetKind.DualReview
                        controller.applyDeskPreset(context = null, preset = preset)
                        controller.saveCurrentDeskLayout(context = null)
                    }
                },
            )
            val futures = pool.invokeAll(tasks, 15L, TimeUnit.SECONDS)
            futures.forEach { future ->
                assertFalse("Concurrent lock-hierarchy worker timed out (possible deadlock)", future.isCancelled)
                future.get()
            }
        } finally {
            pool.shutdownNow()
        }
        assertTrue(controller.state.value.sessions.isNotEmpty())
    }
}
