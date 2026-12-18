package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsEvent
import persona.core.contracts.api.AgentArchives
import persona.core.contracts.api.AgentOperationFailure
import persona.core.contracts.api.AgentOperationPreferences
import persona.core.contracts.api.AgentOperations
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialAgentLifecycleModel
import persona.spacepro.state.SpatialAgentLifecycleState
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.buildAgentTree
import persona.spacepro.state.toDetachedAgentWindowSlice
import java.io.IOException

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave14AgentLifecycleTest {
    private val noopTransport = object : MessageTransport {
        override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
        override val supportsClientOps: Boolean = true
        override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
    }

    private class FakeAgentOperations(
        var pinsDoc: AgentOperationPreferences = AgentOperationPreferences(),
        var mutesDoc: AgentOperationPreferences = AgentOperationPreferences(),
    ) : AgentOperations {
        override val scope: String = "test-hub"
        var pinsFailure: Throwable? = null
        var savePinsFailure: Throwable? = null
        var saveMutesFailure: Throwable? = null
        var renameFailure: Throwable? = null
        var forkFailure: Throwable? = null
        var closeFailure: Throwable? = null
        var deleteFailure: Throwable? = null
        var nextForkId: String = "forked-99"
        val renamedCalls = mutableListOf<Triple<SessionKey, String?, String?>>()
        val closedCalls = mutableListOf<SessionKey>()
        val deletedCalls = mutableListOf<SessionKey>()
        val forkedCalls = mutableListOf<SessionKey>()
        var pinsGate: CompletableDeferred<Unit>? = null
        var mutesGate: CompletableDeferred<Unit>? = null
        var deleteGate: CompletableDeferred<Unit>? = null
        var renameGate: CompletableDeferred<Unit>? = null
        var pinsCallCount: Int = 0
        var failPinsOnCall: Int? = null

        override suspend fun pins(): AgentOperationPreferences {
            pinsCallCount += 1
            pinsGate?.await()
            if (failPinsOnCall == pinsCallCount) {
                throw AgentOperationFailure(uncertain = false, IOException("pins read failed"))
            }
            pinsFailure?.let { throw it }
            return pinsDoc
        }

        override suspend fun mutes(): AgentOperationPreferences {
            mutesGate?.await()
            return mutesDoc
        }

        override suspend fun savePins(value: AgentOperationPreferences) {
            savePinsFailure?.let { throw it }
            pinsDoc = value
        }

        override suspend fun saveMutes(value: AgentOperationPreferences) {
            saveMutesFailure?.let { throw it }
            mutesDoc = value
        }

        override suspend fun renameSession(key: SessionKey, title: String?, tabName: String?) {
            renameGate?.await()
            renameFailure?.let { throw it }
            renamedCalls += Triple(key, title, tabName)
        }

        override suspend fun renameSpace(machineId: String, workspaceId: String, name: String) = Unit

        override suspend fun closeSession(key: SessionKey) {
            closeFailure?.let { throw it }
            closedCalls += key
        }

        override suspend fun deleteSession(key: SessionKey) {
            deleteGate?.await()
            deleteFailure?.let { throw it }
            deletedCalls += key
        }

        override suspend fun forkSession(key: SessionKey): String {
            forkFailure?.let { throw it }
            forkedCalls += key
            return nextForkId
        }
    }

    private class FakeAgentArchives(
        override var supported: Boolean = true,
        initial: List<Session> = emptyList(),
    ) : AgentArchives {
        val archived = initial.toMutableList()
        var listFailure: Throwable? = null
        var archiveFailure: Throwable? = null
        var restoreFailure: Throwable? = null
        val archiveCalls = mutableListOf<SessionKey>()
        val restoreCalls = mutableListOf<SessionKey>()

        override suspend fun list(): List<Session> {
            listFailure?.let { throw it }
            return archived.toList()
        }

        override suspend fun archive(key: SessionKey) {
            archiveFailure?.let { throw it }
            archiveCalls += key
            if (archived.none { it.key == key }) {
                archived += Session(machineId = key.machineId, sessionId = key.sessionId, title = "Archived", archived = true)
            }
        }

        override suspend fun restore(key: SessionKey) {
            restoreFailure?.let { throw it }
            restoreCalls += key
            archived.removeAll { it.key == key }
        }
    }

    private fun liveAgent(
        machineId: String = "mac-1",
        sessionId: String = "a1",
        title: String = "Build SpacePro",
        status: String = "done",
        state: String = "idle",
        spaceName: String? = "persona",
        canFork: Boolean = true,
        assistant: Boolean = false,
        archived: Boolean = false,
        updatedAt: String = "2026-12-18T05:00:00Z",
    ) = Session(
        machineId = machineId,
        sessionId = sessionId,
        title = title,
        cwd = "/Users/alex/persona",
        spaceName = spaceName,
        status = status,
        state = state,
        canFork = canFork,
        assistant = assistant,
        archived = archived,
        updatedAt = updatedAt,
    )

    private fun newLiveController(
        scope: CoroutineScope,
        sessions: List<Session>,
        ops: AgentOperations? = null,
        archives: AgentArchives? = null,
        features: Set<String> = setOf(AgentArchives.FEATURE),
    ): SpatialAppController {
        val controller = SpatialAppController(scope = scope)
        controller.agentOperationsOverride = ops
        controller.agentArchivesOverride = archives
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "test-scope"),
            transport = noopTransport,
            composer = null,
            sessions = sessions,
        )
        controller.seedTestStateForTest(
            controller.state.value.copy(
                hubFeatures = features,
                agentLifecycle = SpatialAgentLifecycleState(
                    archivesSupported = AgentArchives.FEATURE in features || archives?.supported == true,
                ),
            ),
        )
        return controller
    }

    @Test
    fun capabilityGatesEnforceCoreContractsAndSuperRule4() {
        val idleAgent = liveAgent(status = "done", state = "idle", canFork = true)
        val workingAgent = liveAgent(status = "working", state = "working", canFork = false)
        val offlineAgent = liveAgent(status = "offline", state = "offline", canFork = false)
        val assistant = liveAgent(assistant = true, status = "done", state = "idle", canFork = true)
        val archivedAgent = liveAgent(archived = true, status = "done", state = "idle", canFork = true)
        val readOnlySource = liveAgent(status = "done", state = "idle").copy(
            sourceKind = "codex_history",
            capabilities = SessionCapabilities(read = true, send = false, terminal = false, close = false, rename = false),
        )

        assertTrue(SpatialAgentLifecycleModel.canRename(idleAgent))
        assertTrue(SpatialAgentLifecycleModel.canFork(idleAgent))
        assertTrue(SpatialAgentLifecycleModel.canClose(idleAgent))
        assertTrue(SpatialAgentLifecycleModel.canDelete(idleAgent))
        assertTrue(SpatialAgentLifecycleModel.canArchive(idleAgent, archivesSupported = true))
        assertFalse(SpatialAgentLifecycleModel.canArchive(idleAgent, archivesSupported = false))
        assertFalse(SpatialAgentLifecycleModel.canArchive(idleAgent, archivesSupported = true, hasPendingInteraction = true))

        // Working agents cannot be deleted or archived, but can be closed.
        assertTrue(SpatialAgentLifecycleModel.canClose(workingAgent))
        assertFalse(SpatialAgentLifecycleModel.canDelete(workingAgent))
        assertFalse(SpatialAgentLifecycleModel.canArchive(workingAgent, archivesSupported = true))

        // Offline agents can be deleted and archived, not closed.
        assertFalse(SpatialAgentLifecycleModel.canClose(offlineAgent))
        assertTrue(SpatialAgentLifecycleModel.canDelete(offlineAgent))
        assertTrue(SpatialAgentLifecycleModel.canArchive(offlineAgent, archivesSupported = true))

        // Assistant & archived sessions are strictly excluded from Agent lifecycle actions (Super Rule 4).
        assertFalse(SpatialAgentLifecycleModel.canRename(assistant))
        assertFalse(SpatialAgentLifecycleModel.canFork(assistant))
        assertFalse(SpatialAgentLifecycleModel.canClose(assistant))
        assertFalse(SpatialAgentLifecycleModel.canDelete(assistant))
        assertFalse(SpatialAgentLifecycleModel.canArchive(assistant, archivesSupported = true))
        assertFalse(SpatialAgentLifecycleModel.canRename(archivedAgent))
        assertFalse(SpatialAgentLifecycleModel.canClose(archivedAgent))
        assertFalse(SpatialAgentLifecycleModel.canDelete(archivedAgent))

        // Source-declared capability refusal wins.
        assertFalse(SpatialAgentLifecycleModel.canRename(readOnlySource))
        assertFalse(SpatialAgentLifecycleModel.canClose(readOnlySource))
    }

    @Test
    fun pinnedSessionsFloatAboveUnpinnedWhilePreservingNeedsYouFirst() {
        val m1 = Machine(id = "mac-1", name = "Studio", online = true)
        val needsYou = liveAgent(sessionId = "s-needs", status = "blocked", state = "needs_you", updatedAt = "2026-12-18T01:00:00Z")
        val working = liveAgent(sessionId = "s-work", status = "working", state = "working", updatedAt = "2026-12-18T05:00:00Z")
        val idlePinned = liveAgent(sessionId = "s-pin", status = "done", state = "idle", updatedAt = "2026-12-18T02:00:00Z")
        val idleUnpinned = liveAgent(sessionId = "s-idle", status = "done", state = "idle", updatedAt = "2026-12-18T06:00:00Z")

        val state = SpatialUiState(
            machines = listOf(m1),
            sessions = listOf(idleUnpinned, working, idlePinned, needsYou),
            agentLifecycle = SpatialAgentLifecycleState(
                pins = AgentOperationPreferences(sessions = listOf(idlePinned.key.path)),
            ),
        )

        assertEquals(
            listOf("s-needs", "s-pin", "s-work", "s-idle"),
            state.agentSessions.map { it.sessionId },
        )
        val tree = buildAgentTree(listOf(m1), state.agentSessions, setOf(idlePinned.key.path))
        assertEquals(
            listOf("s-needs", "s-pin", "s-work", "s-idle"),
            tree.single().repos.single().worktrees.single().sessions.map { it.sessionId },
        )
    }

    @Test
    fun pinAndMuteFetchBeforeSavePreserveSiblingEditsAndRollBackOnFailure() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", spaceName = "persona")
        val ops = FakeAgentOperations(
            pinsDoc = AgentOperationPreferences(sessions = listOf("mac-1/other-device-pin")),
            mutesDoc = AgentOperationPreferences(spaces = listOf("mac-1/persona")),
        )
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops)

        // Pin merges with sibling device's existing pin on the server.
        controller.toggleAgentPin(a1.key)
        advanceUntilIdle()
        assertEquals(setOf("mac-1/other-device-pin", a1.key.path), ops.pinsDoc.sessions.toSet())
        assertTrue(controller.state.value.agentLifecycle.isPinned(a1))

        // Unmuting an agent inside a muted space adds it to `allowed` (matching iOS/Core parity).
        assertTrue(SpatialAgentLifecycleModel.isMuted(a1, ops.mutesDoc))
        controller.toggleAgentMute(a1.key)
        advanceUntilIdle()
        assertTrue(a1.key.path in ops.mutesDoc.allowed)
        assertFalse(controller.state.value.agentLifecycle.isMuted(a1))

        // Save failure rolls back to authoritative server baseline and reports error scoped to the session.
        ops.savePinsFailure = AgentOperationFailure(uncertain = false, HubFailure(HubError.Server, status = 500, detail = "disk full"))
        controller.toggleAgentPin(a1.key)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isPinned(a1))
        assertNotNull(controller.state.value.agentLifecycle.errorFor(a1.key))
    }

    @Test
    fun renameAndUncertainFailureLockRetryUntilSnapshotReconciles() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", title = "Original Title")
        val ops = FakeAgentOperations()
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops)

        // Blank or unchanged rename is a no-op.
        controller.renameAgentSession(a1.key, "   ")
        controller.renameAgentSession(a1.key, "Original Title")
        advanceUntilIdle()
        assertTrue(ops.renamedCalls.isEmpty())

        // Ambiguous 5xx write locks rename with uncertain code until reconciled.
        ops.renameFailure = AgentOperationFailure(uncertain = true, IOException("timeout"))
        controller.renameAgentSession(a1.key, "Refactored Audio")
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_RENAME, a1.key))
        assertEquals(SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE, controller.state.value.agentLifecycle.errorFor(a1.key))

        // Repeating rename while uncertain is blocked without hitting API.
        ops.renameFailure = null
        controller.renameAgentSession(a1.key, "Refactored Audio")
        advanceUntilIdle()
        assertTrue(ops.renamedCalls.isEmpty())

        // Authoritative snapshot observing the rename unlocks the uncertain key and clears the uncertain error.
        controller.reconcileLiveSnapshotForTest(sessions = listOf(a1.copy(title = "Refactored Audio")))
        assertFalse(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_RENAME, a1.key))
        assertNull(controller.state.value.agentLifecycle.errorFor(a1.key))

        // Subsequent rename succeeds cleanly.
        controller.renameAgentSession(a1.key, "Final Title")
        advanceUntilIdle()
        assertEquals(1, ops.renamedCalls.size)
        assertEquals("Final Title", ops.renamedCalls.single().second)
        assertEquals("Final Title", controller.state.value.sessions.single().title)
    }

    @Test
    fun forkCreatesBranchStubAndOpensItInAgentInspector() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", title = "Main Task", canFork = true)
        val ops = FakeAgentOperations().apply { nextForkId = "a1-branch-42" }
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops)

        controller.forkAgentSession(a1.key)
        advanceUntilIdle()

        val expectedKey = SessionKey("mac-1", "a1-branch-42")
        assertEquals(listOf(a1.key), ops.forkedCalls)
        assertTrue(controller.state.value.sessions.any { it.key == expectedKey })
        assertEquals(SubwindowMode.AgentInspector(expectedKey, SubwindowTab.Chat), controller.state.value.subwindowMode)
    }

    @Test
    fun closeAndDeleteRespectCapabilitiesHideOptimisticallyAndCloseInspector() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val working = liveAgent(sessionId = "s-work", status = "working", state = "working")
        val done = liveAgent(sessionId = "s-done", status = "done", state = "idle")
        val ops = FakeAgentOperations()
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(working, done), ops = ops)

        // Cannot delete a working session.
        controller.deleteAgentSession(working.key)
        advanceUntilIdle()
        assertTrue(ops.deletedCalls.isEmpty())

        // Inspecting `done`, then deleting it closes inspector and hides row until snapshot confirms absence.
        controller.openAgentInSubwindow(done.key, SubwindowTab.Chat)
        controller.deleteAgentSession(done.key)
        advanceUntilIdle()
        assertEquals(listOf(done.key), ops.deletedCalls)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
        assertFalse(controller.state.value.agentSessions.any { it.key == done.key })

        // Reconciling via machine SessionsEvent without `done` clears pendingRemovals.
        controller.applyServerEventForTest(SessionsEvent(machineId = "mac-1", sessions = listOf(working)))
        assertFalse(done.key in controller.state.value.agentLifecycle.pendingRemovals)

        // Closing live working session succeeds.
        controller.closeAgentSession(working.key)
        advanceUntilIdle()
        assertEquals(listOf(working.key), ops.closedCalls)
        assertFalse(controller.state.value.agentSessions.any { it.key == working.key })
    }

    @Test
    fun archiveAndRestoreHonourFeatureGatePendingInteractionsAndListFailure() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val idle = liveAgent(sessionId = "s-idle", status = "done", state = "idle")
        val blocked = liveAgent(sessionId = "s-wait", status = "done", state = "idle")
        val archives = FakeAgentArchives(supported = true)
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(idle, blocked), archives = archives)
        controller.seedTestStateForTest(
            controller.state.value.copy(
                pendingInteractions = listOf(
                    Interaction(
                        id = "req-1",
                        machineId = "mac-1",
                        sessionId = "s-wait",
                        kind = "approval",
                        summary = "Run deploy?",
                    ),
                ),
            ),
        )

        // Session with pending interaction cannot be archived.
        controller.archiveAgentSession(blocked.key)
        advanceUntilIdle()
        assertTrue(archives.archiveCalls.isEmpty())

        // Idle session archives cleanly.
        controller.openAgentInSubwindow(idle.key, SubwindowTab.Chat)
        controller.archiveAgentSession(idle.key)
        advanceUntilIdle()
        assertEquals(listOf(idle.key), archives.archiveCalls)
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
        assertTrue(controller.state.value.agentLifecycle.archivedSessions.any { it.key == idle.key })

        // Restoring succeeds even if the subsequent archive list refresh fails (must NOT undo restore!).
        archives.listFailure = IOException("transient refresh error")
        controller.restoreArchivedAgentSession(idle.key)
        advanceUntilIdle()
        assertEquals(listOf(idle.key), archives.restoreCalls)
        assertFalse(controller.state.value.agentLifecycle.archivedSessions.any { it.key == idle.key })
        assertTrue(controller.state.value.agentSessions.any { it.key == idle.key })
    }

    @Test
    fun stalePrefsLoadCompletionIsDiscardedAfterHubGenerationChange() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1")
        val gate = CompletableDeferred<Unit>()
        val ops = FakeAgentOperations(
            pinsDoc = AgentOperationPreferences(sessions = listOf(a1.key.path)),
        ).apply { pinsGate = gate }
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops)

        controller.refreshAgentLifecyclePreferences()
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.prefsLoading)

        // Exiting Demo / hub teardown bumps lifecycleGen while pins() is still suspended.
        controller.exitDemo()
        gate.complete(Unit)
        advanceUntilIdle()

        assertFalse(controller.state.value.agentLifecycle.isPinned(a1))
        assertFalse(controller.state.value.agentLifecycle.prefsLoading)
    }

    @Test
    fun detachedWindowSliceIsolatesLifecycleChangesPerSession() {
        val a1 = liveAgent(sessionId = "a1", title = "Session One")
        val a2 = liveAgent(sessionId = "a2", title = "Session Two")
        val base = SpatialUiState(
            workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
            sessions = listOf(a1, a2),
        )
        val sliceBefore = base.toDetachedAgentWindowSlice(a1.key)
        val mutatedOther = base.copy(
            agentLifecycle = base.agentLifecycle.copy(
                pins = AgentOperationPreferences(sessions = listOf(a2.key.path)),
                busySessionKeys = setOf(a2.key),
                errorsBySession = mapOf(a2.key to "hub_err_server"),
            ),
        )
        val sliceAfterOther = mutatedOther.toDetachedAgentWindowSlice(a1.key)
        assertEquals(sliceBefore, sliceAfterOther)

        // Per-session success sequence on B must NEVER mutate A's detached slice (P2-6).
        val succeededOther = base.copy(
            agentLifecycle = base.agentLifecycle.copy(
                successSeqBySession = mapOf(a2.key to 3L),
            ),
        )
        assertEquals(sliceBefore, succeededOther.toDetachedAgentWindowSlice(a1.key))

        val renamedSelf = base.copy(
            agentLifecycle = base.agentLifecycle.copy(
                pendingRenames = mapOf(a1.key to "Renamed One"),
            ),
        )
        assertEquals("Renamed One", renamedSelf.toDetachedAgentWindowSlice(a1.key).session?.title)
    }

    @Test
    fun stalePrefsRefreshCannotOverwriteNewerPinStillDeliversMutesAndFailedGetNeverFabricatesPin() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1")
        val a2 = liveAgent(sessionId = "a2")
        val mutesGate = CompletableDeferred<Unit>()
        val ops = FakeAgentOperations(
            mutesDoc = AgentOperationPreferences(sessions = listOf(a2.key.path)),
        ).apply { this.mutesGate = mutesGate }
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1, a2), ops = ops)

        // Start preference refresh (reads empty pins, suspends on mutes()).
        controller.refreshAgentLifecyclePreferences()
        testScheduler.runCurrent()

        // While refresh is suspended, toggle Pin on a1 (only bumps pinsMutationEpoch, NOT mutesMutationEpoch!).
        controller.toggleAgentPin(a1.key)
        testScheduler.runCurrent()

        // Release mutes() -> refresh STILL applies authoritative mutes for a2, and pin commits a1!
        mutesGate.complete(Unit)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isPinned(a1))
        assertTrue(controller.state.value.agentLifecycle.isMuted(a2))

        // Now fail the initial GET pins() for a2 -> MUST NOT fabricate a pin for a2 or lose a1's pin!
        ops.pinsFailure = AgentOperationFailure(uncertain = false, IOException("read failed"))
        controller.toggleAgentPin(a2.key)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isPinned(a1))
        assertFalse(controller.state.value.agentLifecycle.isPinned(a2))
        assertNotNull(controller.state.value.agentLifecycle.errorFor(a2.key))
        // Per-session errors stay isolated (a1 has no error).
        assertNull(controller.state.value.agentLifecycle.errorFor(a1.key))
    }

    @Test
    fun uncertainDeleteClosesInspectorOnLaterConfirmationAndHandlesPreTimeoutEvent() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", status = "done", state = "idle")
        val a2 = liveAgent(sessionId = "a2", status = "done", state = "idle")
        val ops = FakeAgentOperations()
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1, a2), ops = ops)

        // Case 1: Uncertain delete leaves inspector open until snapshot confirms absence -> closes inspector.
        controller.openAgentInSubwindow(a1.key, SubwindowTab.Chat)
        ops.deleteFailure = AgentOperationFailure(uncertain = true, IOException("timeout"))
        controller.deleteAgentSession(a1.key)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_DELETE, a1.key))
        assertEquals(SubwindowMode.AgentInspector(a1.key, SubwindowTab.Chat), controller.state.value.subwindowMode)

        controller.reconcileLiveSnapshotForTest(sessions = listOf(a2))
        assertFalse(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_DELETE, a1.key))
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)

        // Case 2: Confirming SessionsEvent arrives BEFORE HTTP timeout returns -> immediately reconciled & closes inspector.
        controller.openAgentInSubwindow(a2.key, SubwindowTab.Chat)
        val gate = CompletableDeferred<Unit>()
        ops.deleteGate = gate
        ops.deleteFailure = AgentOperationFailure(uncertain = true, IOException("late timeout"))
        controller.deleteAgentSession(a2.key)
        testScheduler.runCurrent()

        controller.applyServerEventForTest(SessionsEvent(machineId = "mac-1", sessions = emptyList()))
        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_DELETE, a2.key))
        assertEquals(SubwindowMode.None, controller.state.value.subwindowMode)
    }

    @Test
    fun uncertainForkBlocksDuplicateBranchAndForkStubIsOfflineAndMinimal() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", status = "done", state = "idle", canFork = true).copy(
            paneId = "herdr:pane-9",
            capabilities = SessionCapabilities(read = true, send = true, close = true, rename = true, terminal = true),
        )
        val ops = FakeAgentOperations().apply {
            forkFailure = AgentOperationFailure(uncertain = true, IOException("dropped"))
        }
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops)

        controller.forkAgentSession(a1.key)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_FORK, a1.key))

        // Retrying fork while uncertain is blocked.
        ops.forkFailure = null
        controller.forkAgentSession(a1.key)
        advanceUntilIdle()
        assertTrue(ops.forkedCalls.isEmpty())

        // Passive complete snapshot with no new branch OR an unrelated new Agent session on the same machine MUST NOT unlock uncertain fork!
        val unrelatedNew = liveAgent(sessionId = "unrelated-new", status = "working", state = "working")
        controller.reconcileLiveSnapshotForTest(sessions = listOf(a1, unrelatedNew))
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_FORK, a1.key))

        // A failed or disconnected verification refresh MUST keep OP_FORK locked!
        controller.snapshotRefreshOverrideForTest = { _, onComplete -> onComplete?.invoke(false) }
        controller.verifyUncertainAgentSession(a1.key)
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_FORK, a1.key))
        assertFalse(controller.state.value.agentLifecycle.isBusy(a1.key))

        // Only a succeeded explicit verification refresh unlocks fork; subsequent fork produces minimal offline stub.
        controller.snapshotRefreshOverrideForTest = { _, onComplete -> onComplete?.invoke(true) }
        controller.verifyUncertainAgentSession(a1.key)
        assertFalse(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_FORK, a1.key))

        ops.nextForkId = "a1-fork-77"
        controller.forkAgentSession(a1.key)
        advanceUntilIdle()
        val stub = controller.state.value.sessions.first { it.sessionId == "a1-fork-77" }
        assertEquals("offline", stub.status)
        assertNull(stub.paneId)
        assertNull(stub.capabilities)
        assertFalse(SpatialAgentLifecycleModel.canClose(stub))
    }

    @Test
    fun confirmedRenameDoesNotMaskReturnToOriginalTitleAndLateArchiveListDoesNotResurrectActiveRow() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", title = "V1", status = "done", state = "idle")
        val archivedA2 = liveAgent(sessionId = "a2", title = "Stale Archived", archived = true)
        val ops = FakeAgentOperations()
        val archives = FakeAgentArchives(supported = true, initial = listOf(archivedA2))
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops, archives = archives)

        // Rename V1 -> V2, then another device reverts to V1 in a subsequent snapshot -> V1 MUST NOT be masked!
        controller.renameAgentSession(a1.key, "V2")
        advanceUntilIdle()
        controller.reconcileLiveSnapshotForTest(sessions = listOf(a1.copy(title = "V1")))
        assertEquals("V1", controller.state.value.agentSessions.first { it.key == a1.key }.title)
        assertFalse(a1.key in controller.state.value.agentLifecycle.pendingRenames)

        // Seed archived list + live authoritative row for a2; restore MUST NOT overwrite newer live row,
        // and a stale archive list containing a2 MUST NOT resurrect a2 into archivedSessions!
        val newerLiveA2 = liveAgent(sessionId = "a2", title = "Fresh Live Title", status = "working", state = "working")
        controller.seedTestStateForTest(
            controller.state.value.copy(
                sessions = listOf(a1, newerLiveA2),
                agentLifecycle = controller.state.value.agentLifecycle.copy(
                    archivedSessions = listOf(archivedA2),
                    archivesLoaded = true,
                ),
            ),
        )
        // Even if archives.list() still returns archivedA2 due to race, active sessions win.
        controller.refreshArchivedAgentSessions()
        advanceUntilIdle()
        assertFalse(controller.state.value.agentLifecycle.archivedSessions.any { it.key == archivedA2.key })
        assertEquals("Fresh Live Title", controller.state.value.sessions.first { it.key == archivedA2.key }.title)
    }

    @Test
    fun uncertainRestoreBlocksImmediateRetryAndPreservesUncertainNoticeUntilResolved() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val archived = liveAgent(sessionId = "a-arch", title = "Old Work", archived = true)
        val archives = FakeAgentArchives(supported = true, initial = listOf(archived)).apply {
            restoreFailure = IOException("socket timeout")
        }
        val controller = newLiveController(CoroutineScope(dispatcher), emptyList(), archives = archives)
        controller.refreshArchivedAgentSessions()
        advanceUntilIdle()
        assertEquals(1, controller.state.value.agentLifecycle.archivedSessions.size)

        // Timeout on restore locks OP_RESTORE and preserves UNCERTAIN_ERROR_CODE even after triggered archive list refresh.
        controller.restoreArchivedAgentSession(archived.key)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_RESTORE, archived.key))
        assertEquals(SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE, controller.state.value.agentLifecycle.archivesError)

        // Retrying restore while uncertain is blocked.
        archives.restoreFailure = null
        controller.restoreArchivedAgentSession(archived.key)
        advanceUntilIdle()
        assertTrue(archives.restoreCalls.isEmpty())

        // Once authoritative snapshot shows the session restored (non-archived), uncertainty & error clear.
        controller.reconcileLiveSnapshotForTest(sessions = listOf(archived.copy(archived = false)))
        assertFalse(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_RESTORE, archived.key))
        assertNull(controller.state.value.agentLifecycle.archivesError)
    }

    @Test
    fun supervisorHeldPendingInteractionBlocksArchiveParityWithAndroidAgents() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", status = "done", state = "idle")
        val archives = FakeAgentArchives(supported = true)
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), archives = archives)
        controller.seedTestStateForTest(
            controller.state.value.copy(
                pendingInteractions = listOf(
                    Interaction(
                        id = "held-1",
                        machineId = "mac-1",
                        sessionId = "a1",
                        kind = "approval",
                        delegating = true,
                    ),
                ),
            ),
        )
        // Even though actionableInteractions is empty (supervisor-held), archive MUST still be blocked.
        assertTrue(controller.state.value.actionableInteractions.isEmpty())
        controller.archiveAgentSession(a1.key)
        advanceUntilIdle()
        assertTrue(archives.archiveCalls.isEmpty())
    }

    @Test
    fun walReplayPreservesConcurrentWsMutationsAndOtherMachinesInSnapshot() {
        val runtime = persona.spacepro.state.SpatialHubRuntime()
        val m1A = liveAgent(machineId = "m1", sessionId = "s1", title = "Machine 1")
        val m2Old = liveAgent(machineId = "m2", sessionId = "s2", title = "Machine 2 Stale")
        val m2Fresh = liveAgent(machineId = "m2", sessionId = "s2", title = "Machine 2 Live")
        val startSessionsSeq = runtime.sessionsEventSeq
        val startInteractionsSeq = runtime.interactionsEventSeq

        // Concurrent WS update arrives for m2 while HTTP snapshot (containing both m1 & stale m2) is in-flight.
        runtime.recordSessionRowEventLocked(m2Fresh)
        val replayedSessions = runtime.replaySessionsSinceLocked(listOf(m1A, m2Old), startSessionsSeq)
        assertNotNull(replayedSessions)
        assertEquals(2, replayedSessions!!.size)
        assertEquals("Machine 1", replayedSessions.first { it.key == m1A.key }.title)
        assertEquals("Machine 2 Live", replayedSessions.first { it.key == m2Old.key }.title)

        // Concurrent WS resolution removes i1 while HTTP snapshot contains both i1 and i2 -> i2 preserved, i1 removed!
        val i1 = Interaction(id = "i1", machineId = "m1", sessionId = "s1", kind = "approval")
        val i2 = Interaction(id = "i2", machineId = "m2", sessionId = "s2", kind = "approval")
        runtime.recordInteractionMutationLocked("i1", null)
        val replayedInteractions = runtime.replayInteractionsSinceLocked(listOf(i1, i2), startInteractionsSeq)
        assertNotNull(replayedInteractions)
        assertEquals(listOf("i2"), replayedInteractions!!.map { it.id })
    }

    @Test
    fun unrelatedSessionEventDuringRenameDoesNotPreventConfirmedTitleUpdate() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(machineId = "m1", sessionId = "a1", title = "Old Name")
        val other = liveAgent(machineId = "m2", sessionId = "b1", title = "Other")
        val gate = CompletableDeferred<Unit>()
        val ops = FakeAgentOperations().apply { renameGate = gate }
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1, other), ops = ops)

        controller.renameAgentSession(a1.key, "Confirmed Name")
        runCurrent()
        // Unrelated machine m2 receives a session update while a1's rename HTTP call is in flight.
        controller.reconcileMachineSessionsForTest(machineId = "m2", sessions = listOf(other.copy(title = "Other Updated")))
        gate.complete(Unit)
        advanceUntilIdle()

        assertEquals("Confirmed Name", controller.state.value.sessions.first { it.key == a1.key }.title)
    }

    @Test
    fun savedPromptDeleteRejectsStaleConfirmationAfterConcurrentEdit() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val controller = SpatialAppController(CoroutineScope(dispatcher))
        val original = persona.core.contracts.api.SavedPrompt(id = "p1", name = "Old", text = "Old body")
        val updated = persona.core.contracts.api.SavedPrompt(id = "p1", name = "Edited", text = "New body")
        controller.seedTestStateForTest(
            controller.state.value.copy(
                savedPrompts = persona.spacepro.state.SpatialSavedPromptsState(
                    prompts = listOf(updated),
                ),
            ),
        )
        // Confirming delete with stale (name, text) snapshot from before concurrent edit MUST NOT delete!
        controller.deleteSavedPrompt(original.id, expectedName = original.name, expectedText = original.text)
        advanceUntilIdle()
        assertEquals(listOf(updated), controller.state.value.savedPrompts.prompts)
    }

    @Test
    fun preservedStarredStubDoesNotHideArchivedAgentFromRestoreDrawer() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val archived = liveAgent(sessionId = "a-arch", title = "Archived Work", archived = true)
        val archives = FakeAgentArchives(supported = true, initial = listOf(archived))
        val controller = newLiveController(CoroutineScope(dispatcher), emptyList(), archives = archives)

        // Opening a starred message from the archived Agent creates a preserved stub in searchOpenedSessions.
        controller.ensureAgentSessionStubForTest(archived.key, archived.title)
        controller.refreshArchivedAgentSessions()
        advanceUntilIdle()

        assertTrue(controller.state.value.agentLifecycle.archivedSessions.any { it.key == archived.key })
    }

    @Test
    fun uncertainCloseConfirmedByOfflineRowRetainsAuthoritativeOfflineSession() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val a1 = liveAgent(sessionId = "a1", title = "Running Agent", status = "working", state = "working")
        val ops = FakeAgentOperations().apply {
            closeFailure = AgentOperationFailure(uncertain = true, IOException("timeout"))
        }
        val controller = newLiveController(CoroutineScope(dispatcher), listOf(a1), ops = ops)

        controller.closeAgentSession(a1.key)
        advanceUntilIdle()
        assertTrue(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_CLOSE, a1.key))

        // Machine SessionsEvent confirms close via authoritative offline row -> lock clears AND offline row stays visible!
        val offlineA1 = a1.copy(status = "offline", state = "offline")
        controller.reconcileMachineSessionsForTest(a1.machineId, listOf(offlineA1))
        assertFalse(controller.state.value.agentLifecycle.isUncertain(SpatialAgentLifecycleModel.OP_CLOSE, a1.key))
        val retained = controller.state.value.sessions.firstOrNull { it.key == a1.key }
        assertNotNull(retained)
        assertEquals("offline", retained!!.status)
    }
}
