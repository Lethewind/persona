package persona.spacepro

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.AgentWorkspace
import persona.core.contracts.api.AgentWorkspaceCatalog
import persona.core.contracts.api.SparsePreset
import persona.core.contracts.api.WorktreeComposerOptions
import persona.core.contracts.api.WorktreeCreateOutcome
import persona.core.contracts.api.WorktreeCreateRequest
import persona.core.contracts.api.WorktreeCreated
import persona.core.contracts.api.WorktreeDeletion
import persona.core.contracts.api.WorktreeDeletionPreview
import persona.core.contracts.api.WorktreeDeletionResult
import persona.core.contracts.api.WorktreeManagement
import persona.core.contracts.api.WorktreePrepare
import persona.core.contracts.api.WorktreeSource
import persona.core.contracts.api.WorktreeSources
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorktreeAccess
import persona.spacepro.state.SpatialWorktreeBlockReason
import persona.spacepro.state.SpatialWorktreeBranchProblem
import persona.spacepro.state.SpatialWorktreeBuildResult
import persona.spacepro.state.SpatialWorktreeCreatePhase
import persona.spacepro.state.SpatialWorktreeDraft
import persona.spacepro.state.SpatialWorktreeErrorKind
import persona.spacepro.state.SpatialWorktreeModel
import persona.spacepro.state.SpatialWorktreeMutationPhase
import persona.spacepro.state.SpatialWorktreeNoticeKind
import persona.spacepro.state.SpatialWorktreeTarget
import persona.spacepro.state.SpatialWorktreesCoordinator

class SpaceProWave31WorktreeManagerTest {

    private val machineId = "mac-studio-1"

    private fun testMachine(online: Boolean = true, engine: String = "orca"): Machine = Machine(
        id = machineId,
        name = "Mac Studio",
        online = online,
        engine = engine,
        engineHosts = listOf(engine),
    )

    private fun mainWs(): AgentWorkspace = AgentWorkspace(
        id = "$machineId:orca:ws-main",
        machineId = machineId,
        source = SpatialWorktreeModel.ORCA_KIND,
        sourceId = "ws-main",
        title = "persona",
        cwd = "/workspace/persona",
        branch = "main",
        isMain = true,
        workspaceKind = "git",
        online = true,
        available = true,
    )

    private fun linkedWs(parentId: String? = "ws-main"): AgentWorkspace = AgentWorkspace(
        id = "$machineId:orca:ws-feat",
        machineId = machineId,
        source = SpatialWorktreeModel.ORCA_KIND,
        sourceId = "ws-feat",
        title = "Wave 31",
        cwd = "/workspace/worktrees/wave31",
        branch = "feat/wave31",
        parentSourceId = parentId,
        isMain = false,
        workspaceKind = "git",
        online = true,
        available = true,
    )

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeWorktreeManagement(
        var isFullAccess: Boolean = true,
        var onPrepare: suspend (String, String, Boolean) -> WorktreePrepare = { wsId, _, composer ->
            WorktreePrepare(
                root = "/workspace/persona",
                repoName = "persona",
                branch = "main",
                path = "/workspace/worktrees",
                automaticName = true,
                composer = if (composer) {
                    WorktreeComposerOptions(
                        project = "persona",
                        baseRef = "origin/main",
                        refs = listOf("origin/main", "origin/release"),
                        presets = listOf(SparsePreset("ui", "UI", listOf("android/spacepro"))),
                        capabilities = listOf("create", "branch_override", "source.github", "sparse_presets"),
                    )
                } else {
                    null
                },
            )
        },
        var onCreate: suspend (WorktreeCreateRequest, String) -> WorktreeCreateOutcome = { req, _ ->
            WorktreeCreateOutcome.Created(
                WorktreeCreated(
                    workspaceId = "ws-created-1",
                    path = req.path ?: "/workspace/worktrees/new",
                    branch = req.branchOverride ?: req.branch ?: "feat/new",
                ),
            )
        },
        var onReceipt: suspend (String) -> String = { "pending" },
        var onSources: suspend (String) -> WorktreeSources = { q ->
            WorktreeSources(
                items = listOf(WorktreeSource(type = "issue", number = 36059, title = "Worktree $q", url = "https://github.com/nwverse/persona/issues/36059")),
            )
        },
        var onSavePreset: suspend (String, String) -> SparsePreset = { name, dirs ->
            SparsePreset(id = "preset-saved", name = name, directories = dirs.lines())
        },
        var onRename: suspend (String, String) -> String = { _, _ -> "ok" },
        var onPreviewDelete: suspend (String) -> WorktreeDeletionPreview = { wsId ->
            WorktreeDeletionPreview(
                workspaceId = wsId,
                kind = SpatialWorktreeModel.ORCA_KIND,
                hostId = "local",
                instanceId = "orca-inst-1",
                path = "/workspace/worktrees/wave31",
                branch = "feat/wave31",
                dirty = 2,
                folder = false,
                previewToken = "tok-valid-1",
                closeOnly = false,
            )
        },
        var onFullAccess: suspend (String) -> Boolean = { isFullAccess },
        var onDelete: suspend (WorktreeDeletion) -> WorktreeDeletionResult = { del ->
            WorktreeDeletionResult(workspaceId = del.workspaceId, removed = true, state = "removed", branchDeleted = del.deleteBranch)
        },
    ) : WorktreeManagement {
        override suspend fun fullAccess(machineId: String): Boolean = onFullAccess(machineId)
        override suspend fun prepareWorktree(machineId: String, workspaceId: String, kind: String, composer: Boolean): WorktreePrepare =
            onPrepare(workspaceId, kind, composer)
        override suspend fun createWorktree(machineId: String, request: WorktreeCreateRequest, operationId: String): WorktreeCreateOutcome =
            onCreate(request, operationId)
        override suspend fun worktreeReceipt(machineId: String, operationId: String): String =
            onReceipt(operationId)
        override suspend fun worktreeSources(machineId: String, workspaceId: String, kind: String, query: String): WorktreeSources =
            onSources(query)
        override suspend fun saveWorktreePreset(machineId: String, workspaceId: String, kind: String, name: String, directories: String): SparsePreset =
            onSavePreset(name, directories)
        override suspend fun renameWorktree(machineId: String, workspaceId: String, kind: String, name: String): String =
            onRename(workspaceId, name)
        override suspend fun previewWorktreeDeletion(machineId: String, workspaceId: String, kind: String): WorktreeDeletionPreview =
            onPreviewDelete(workspaceId)
        override suspend fun deleteWorktree(machineId: String, deletion: WorktreeDeletion): WorktreeDeletionResult =
            onDelete(deletion)
    }

    private class FakeAgentCreationService(
        var onCatalog: suspend (String) -> AgentWorkspaceCatalog,
        override val worktrees: WorktreeManagement?,
    ) : AgentCreationService {
        override val scope: String = "hub-test"
        override suspend fun launchers(machineId: String): List<AgentLauncher> = emptyList()
        override suspend fun directories(machineId: String, path: String): AgentDirectories = AgentDirectories(path = path)
        override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult =
            throw UnsupportedOperationException("start")
        override suspend fun operation(operationId: String): AgentStartResult =
            throw UnsupportedOperationException("operation")
        override suspend fun workspaceCatalog(machineId: String): AgentWorkspaceCatalog = onCatalog(machineId)
    }

    @Test
    fun worktreeModelEnforcesGatingBranchValidationNoSilentDowngradeAndPreviewIntegrity() {
        val main = mainWs()
        val linked = linkedWs()
        val rows = listOf(main, linked)
        val machines = listOf(testMachine())

        val mainGate = SpatialWorktreeModel.resolveGate(
            SpatialWorktreeModel.targetOf(main), rows, machines, SpatialWorktreeAccess.Full,
        )
        assertTrue(mainGate.canCreate)
        assertTrue(mainGate.canRename)
        assertFalse(mainGate.canDelete)
        assertTrue(mainGate.hasChildren)
        assertEquals(SpatialWorktreeBlockReason.HasChildren, mainGate.deleteProtection)

        // Main without children is still protected as main checkout.
        val soloMainGate = SpatialWorktreeModel.resolveGate(
            SpatialWorktreeModel.targetOf(main), listOf(main), machines, SpatialWorktreeAccess.Full,
        )
        assertFalse(soloMainGate.canDelete)
        assertEquals(SpatialWorktreeBlockReason.ProtectedMain, soloMainGate.deleteProtection)

        // Linked worktree with Full access can be deleted; ReadOnly blocks all writes.
        val linkedTarget = SpatialWorktreeModel.targetOf(linked)
        val linkedGate = SpatialWorktreeModel.resolveGate(linkedTarget, rows, machines, SpatialWorktreeAccess.Full)
        assertTrue(linkedGate.canDelete)
        assertTrue(linkedGate.canReconcile)
        val roGate = SpatialWorktreeModel.resolveGate(linkedTarget, rows, machines, SpatialWorktreeAccess.ReadOnly)
        assertFalse(roGate.canCreate)
        assertFalse(roGate.canRename)
        assertFalse(roGate.canDelete)
        assertEquals(SpatialWorktreeBlockReason.ReadOnly, roGate.blockReason)

        // Dispatched removal can STILL be reconciled even after row vanished from catalog.
        val reconcileAfterGone = SpatialWorktreeModel.resolveGate(linkedTarget, listOf(main), machines, SpatialWorktreeAccess.Full)
        assertFalse(reconcileAfterGone.canDelete)
        assertTrue(reconcileAfterGone.canReconcile)

        // Branch validation rules.
        assertNull(SpatialWorktreeModel.branchProblem("feat/wave-31_ok"))
        assertEquals(SpatialWorktreeBranchProblem.Required, SpatialWorktreeModel.branchProblem("   "))
        assertEquals(SpatialWorktreeBranchProblem.LeadingDash, SpatialWorktreeModel.branchProblem("-bad"))
        assertEquals(SpatialWorktreeBranchProblem.InvalidChars, SpatialWorktreeModel.branchProblem("bad space"))
        assertEquals(SpatialWorktreeBranchProblem.InvalidPattern, SpatialWorktreeModel.branchProblem("a..b"))
        assertEquals(SpatialWorktreeBranchProblem.InvalidEdges, SpatialWorktreeModel.branchProblem("foo.lock"))
        assertEquals(SpatialWorktreeBranchProblem.InvalidPart, SpatialWorktreeModel.branchProblem("a/.hidden"))
        assertEquals("/worktrees/feat-wave-31", SpatialWorktreeModel.suggestedPath("/worktrees/", "feat/Wave 31"))

        // Capability gating & no silent downgrade in basic mode.
        val composerPrep = WorktreePrepare(
            root = "/workspace/persona",
            path = "/workspace/worktrees",
            automaticName = false,
            composer = WorktreeComposerOptions(
                baseRef = "origin/main",
                refs = listOf("origin/main"),
                presets = listOf(SparsePreset("ui", "UI", listOf("android/spacepro"))),
                capabilities = listOf("create"),
            ),
        )
        // Sending branch override without `branch_override` capability is refused.
        assertEquals(
            SpatialWorktreeBuildResult.Unsupported,
            SpatialWorktreeModel.buildCreateRequest(
                SpatialWorktreeModel.targetOf(main),
                SpatialWorktreeDraft(branch = "feat/x"),
                composerPrep,
            ),
        )
        // Basic mode refuses advanced composer fields rather than silently dropping them.
        assertEquals(
            SpatialWorktreeBuildResult.Unsupported,
            SpatialWorktreeModel.buildCreateRequest(
                SpatialWorktreeModel.targetOf(main),
                SpatialWorktreeDraft(basicMode = true, note = "composer-only note", branch = "feat/x"),
                composerPrep.copy(composer = null),
            ),
        )
        // Basic mode succeeds cleanly with branch + auto-suggested path.
        val basicBuilt = SpatialWorktreeModel.buildCreateRequest(
            SpatialWorktreeModel.targetOf(main),
            SpatialWorktreeDraft(basicMode = true, branch = "feat/basic-ok"),
            composerPrep.copy(composer = null),
        )
        assertTrue(basicBuilt is SpatialWorktreeBuildResult.Ready)
        assertEquals("/workspace/worktrees/feat-basic-ok", (basicBuilt as SpatialWorktreeBuildResult.Ready).request.path)

        // Preview verification rejects mismatched path, closeOnly, remote hostId, or missing token.
        val validPreview = WorktreeDeletionPreview(
            workspaceId = linkedTarget.workspaceId,
            kind = linkedTarget.kind,
            hostId = "local",
            instanceId = "inst-1",
            path = linkedTarget.cwd,
            branch = "feat/wave31",
            dirty = 1,
            folder = false,
            previewToken = "tok-1",
            closeOnly = false,
        )
        assertTrue(SpatialWorktreeModel.previewMatchesTarget(linkedTarget, validPreview))
        assertFalse(SpatialWorktreeModel.previewMatchesTarget(linkedTarget, validPreview.copy(path = "/other/path")))
        assertFalse(SpatialWorktreeModel.previewMatchesTarget(linkedTarget, validPreview.copy(hostId = "remote")))
        assertFalse(SpatialWorktreeModel.previewMatchesTarget(linkedTarget, validPreview.copy(closeOnly = true)))
        assertFalse(SpatialWorktreeModel.previewMatchesTarget(linkedTarget, validPreview.copy(previewToken = "")))
        assertFalse(SpatialWorktreeModel.previewMatchesTarget(linkedTarget, validPreview.copy(dirty = null)))

        // Error redaction strips credentials & stays surrogate-safe at the 320-char boundary.
        val secretErr = HubFailure(HubError.Server, status = 409, message = "https://hub.example.com/?token=secret_abc_999 failed")
        val redactedErr = SpatialWorktreeModel.redactErrorText(secretErr, "en")
        assertFalse(redactedErr.contains("secret_abc_999"))
        val straddling = "z".repeat(319) + "\uD83D\uDE80" + "tail"
        val truncated = SpatialWorktreeModel.redactText(straddling)
        assertTrue(truncated.endsWith("…"))
        assertEquals(320, truncated.length)
        assertFalse(Character.isHighSurrogate(truncated[truncated.length - 2]))
    }

    @Test
    fun liveCoordinatorEnforcesIdempotentCreateReceiptReplayPreviewDeleteReconcileAndClear() = runBlocking {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState(machines = listOf(testMachine())))
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val hubGen = AtomicLong(1L)
        val opCounter = AtomicInteger(1)
        val recordedOpIds = mutableListOf<String>()
        var createMode = "pending"
        var receiptState = "pending"
        val deleteCalls = mutableListOf<WorktreeDeletion>()
        var deleteMode = "fail_uncertain"
        val cancelStarted = CountDownLatch(1)
        val cancelObserved = CountDownLatch(1)

        val main = mainWs()
        val linked = linkedWs()
        val fakeWorktrees = FakeWorktreeManagement(
            onCreate = { req, opId ->
                recordedOpIds.add(opId)
                when (createMode) {
                    "pending" -> WorktreeCreateOutcome.Pending
                    "network_drop" -> throw IllegalStateException("socket closed")
                    "created" -> WorktreeCreateOutcome.Created(
                        WorktreeCreated(workspaceId = "ws-new-99", path = "/workspace/worktrees/new", branch = req.branchOverride ?: "feat/new"),
                    )
                    else -> WorktreeCreateOutcome.Unknown
                }
            },
            onReceipt = { receiptState },
            onDelete = { del ->
                deleteCalls.add(del)
                when (deleteMode) {
                    "fail_uncertain" -> throw IllegalStateException("gateway timeout")
                    "removed" -> WorktreeDeletionResult(workspaceId = del.workspaceId, removed = true, state = "removed")
                    "hang" -> {
                        cancelStarted.countDown()
                        try {
                            CompletableDeferred<Unit>().await()
                        } finally {
                            cancelObserved.countDown()
                        }
                        WorktreeDeletionResult()
                    }
                    else -> WorktreeDeletionResult(workspaceId = del.workspaceId, removed = false, state = "unknown")
                }
            },
        )
        val fakeCreation = FakeAgentCreationService(
            onCatalog = { AgentWorkspaceCatalog(workspaces = listOf(main, linked), complete = true) },
            worktrees = fakeWorktrees,
        )

        val coordinator = SpatialWorktreesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeHubScopeLocked = { "hub-test" },
            activeTokenLocked = { "tok" },
            activeHubUrlLocked = { "https://hub.example.com" },
            creationServiceProvider = { fakeCreation },
            newOperationId = { "00000000-0000-0000-0000-00000000000${opCounter.getAndIncrement()}" },
        )

        try {
            // Load catalog + fullAccess.
            coordinator.refreshMachineWorktrees(machineId, expectedHubGen = 1L)
            awaitCondition {
                val m = state.value.worktrees.machine(machineId)
                m.loaded && m.access == SpatialWorktreeAccess.Full && m.workspaces.size == 2
            }

            // Open create composer -> prepare -> search GitHub sources -> save sparse preset.
            val mainTarget = SpatialWorktreeModel.targetOf(main)
            coordinator.openCreateWorktree(mainTarget, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.phase == SpatialWorktreeCreatePhase.Ready }
            coordinator.searchWorktreeSources(mainTarget.key, "36059", expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.sources?.size == 1 }
            coordinator.saveWorktreePreset(mainTarget.key, "Mobile", "android/spacepro", expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.draft?.presetId == "preset-saved" }

            // Create idempotency: Pending outcome locks form & keeps SAME operationId on replay.
            coordinator.submitCreateWorktree(mainTarget.key, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.phase == SpatialWorktreeCreatePhase.Pending }
            assertEquals(1, recordedOpIds.size)
            val firstOpId = recordedOpIds.first()
            assertTrue(state.value.worktrees.createBySourceKey[mainTarget.key]!!.locked)

            // Re-submit replays SAME operationId and completes Created.
            createMode = "created"
            coordinator.submitCreateWorktree(mainTarget.key, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.phase == SpatialWorktreeCreatePhase.Created }
            assertEquals(listOf(firstOpId, firstOpId), recordedOpIds)
            assertEquals(SpatialWorktreeNoticeKind.Created, state.value.worktrees.machine(machineId).feedback?.noticeKind)

            // Rename linked worktree.
            val linkedTarget = SpatialWorktreeModel.targetOf(linked)
            coordinator.openRenameWorktree(linkedTarget, expectedHubGen = 1L)
            coordinator.renameWorktree(linkedTarget, "Wave 31 Renamed", expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.machine(machineId).feedback?.noticeKind == SpatialWorktreeNoticeKind.Renamed }

            // Previewed deletion with dirty=2 refuses discardChanges=false, then dispatches once,
            // transitions to Uncertain on timeout (blocking re-delete), and reconciles with SAME token!
            coordinator.openAndPreviewDeleteWorktree(linkedTarget, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.phase == SpatialWorktreeMutationPhase.Ready }

            // Must refuse without discardChanges=true because dirty == 2.
            coordinator.confirmDeleteWorktree(linkedTarget, discardChanges = false, deleteBranch = true, expectedHubGen = 1L)
            assertEquals(0, deleteCalls.size)

            // Dispatch with discardChanges=true -> fails with timeout -> Uncertain + dispatched=true.
            coordinator.confirmDeleteWorktree(linkedTarget, discardChanges = true, deleteBranch = true, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.phase == SpatialWorktreeMutationPhase.Uncertain }
            assertEquals(1, deleteCalls.size)
            assertTrue(deleteCalls.first().force)
            assertTrue(deleteCalls.first().deleteBranch)
            assertFalse(deleteCalls.first().reconcile)
            assertTrue(state.value.worktrees.mutationByTargetKey[linkedTarget.key]!!.dispatched)

            // Duplicate confirmDeleteWorktree is refused while dispatched!
            coordinator.confirmDeleteWorktree(linkedTarget, discardChanges = true, deleteBranch = true, expectedHubGen = 1L)
            assertEquals(1, deleteCalls.size)

            // Reconcile checks status with SAME previewToken and reconcile=true -> Removed!
            deleteMode = "removed"
            coordinator.reconcileDeleteWorktree(linkedTarget, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.phase == SpatialWorktreeMutationPhase.Removed }
            assertEquals(2, deleteCalls.size)
            assertTrue(deleteCalls[1].reconcile)
            assertEquals("tok-valid-1", deleteCalls[1].previewToken)
            assertEquals(SpatialWorktreeNoticeKind.Removed, state.value.worktrees.machine(machineId).feedback?.noticeKind)

            // Preview mismatch rejects safely with PreviewMismatch errorKind.
            fakeWorktrees.onPreviewDelete = { wsId ->
                WorktreeDeletionPreview(workspaceId = wsId, kind = "orca", hostId = "remote", path = linkedTarget.cwd, previewToken = "bad")
            }
            val linked2 = linked.copy(sourceId = "ws-feat-2", cwd = "/workspace/worktrees/wave31-b")
            fakeCreation.onCatalog = { AgentWorkspaceCatalog(workspaces = listOf(main, linked2), complete = true) }
            coordinator.refreshMachineWorktrees(machineId, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.machine(machineId).workspaces.any { it.sourceId == "ws-feat-2" } }
            val target2 = SpatialWorktreeModel.targetOf(linked2)
            coordinator.openAndPreviewDeleteWorktree(target2, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[target2.key]?.errorKind == SpatialWorktreeErrorKind.PreviewMismatch }

            // clearLocked() cancels in-flight deletion job cleanly.
            fakeWorktrees.onPreviewDelete = { wsId ->
                WorktreeDeletionPreview(
                    workspaceId = wsId,
                    kind = "orca",
                    hostId = "local",
                    instanceId = "inst-2",
                    path = target2.cwd,
                    branch = "feat/b",
                    dirty = 0,
                    folder = false,
                    previewToken = "tok-2",
                    closeOnly = false,
                )
            }
            coordinator.openAndPreviewDeleteWorktree(target2, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[target2.key]?.phase == SpatialWorktreeMutationPhase.Ready }
            deleteMode = "hang"
            coordinator.confirmDeleteWorktree(target2, discardChanges = false, deleteBranch = false, expectedHubGen = 1L)
            assertTrue(cancelStarted.await(2, TimeUnit.SECONDS))
            synchronized(lock) {
                hubGen.incrementAndGet()
                coordinator.clearLocked()
            }
            assertTrue(cancelObserved.await(2, TimeUnit.SECONDS))
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun demoModeExercisesFullWorktreeCreateRenameAndPreviewedDeleteLifecycle() {
        val lock = Any()
        val demoMachine = Machine(id = machineId, name = "Demo Mac", online = true)
        val state = MutableStateFlow(SpatialUiState(machines = listOf(demoMachine)))
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)

        val coordinator = SpatialWorktreesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeHubScopeLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
        )
        try {
            coordinator.refreshMachineWorktrees(machineId)
            val initial = state.value.worktrees.machine(machineId)
            assertTrue(initial.loaded)
            assertEquals(SpatialWorktreeAccess.Full, initial.access)
            assertEquals(3, initial.workspaces.size)

            // Create new worktree from persona main.
            val mainTarget = SpatialWorktreeModel.targetOf(initial.workspaces.first())
            coordinator.openCreateWorktree(mainTarget)
            assertEquals(SpatialWorktreeCreatePhase.Ready, state.value.worktrees.createBySourceKey[mainTarget.key]?.phase)
            coordinator.searchWorktreeSources(mainTarget.key, "36059")
            assertEquals(1, state.value.worktrees.createBySourceKey[mainTarget.key]?.sources?.size)
            coordinator.updateCreateDraft(mainTarget.key) { d, _ -> d.copy(name = "Demo WT", branch = "feat/demo-wt") }
            coordinator.submitCreateWorktree(mainTarget.key)
            assertEquals(4, state.value.worktrees.machine(machineId).workspaces.size)
            assertEquals(SpatialWorktreeNoticeKind.Created, state.value.worktrees.machine(machineId).feedback?.noticeKind)

            // Rename linked worktree.
            val linked = state.value.worktrees.machine(machineId).workspaces.first { it.sourceId == "ws-persona-wave31" }
            val linkedTarget = SpatialWorktreeModel.targetOf(linked)
            coordinator.renameWorktree(linkedTarget, "Renamed SpacePro WT")
            assertEquals(
                "Renamed SpacePro WT",
                state.value.worktrees.machine(machineId).workspaces.first { it.sourceId == "ws-persona-wave31" }.title,
            )

            // Delete preview shows dirty=2, refuses without discardChanges, succeeds with discardChanges=true.
            val renamedTarget = SpatialWorktreeModel.targetOf(
                state.value.worktrees.machine(machineId).workspaces.first { it.sourceId == "ws-persona-wave31" },
            )
            coordinator.openAndPreviewDeleteWorktree(renamedTarget)
            val preview = state.value.worktrees.mutationByTargetKey[renamedTarget.key]?.preview
            assertNotNull(preview)
            assertEquals(2, preview!!.dirty)
            coordinator.confirmDeleteWorktree(renamedTarget, discardChanges = false, deleteBranch = false)
            assertEquals(4, state.value.worktrees.machine(machineId).workspaces.size)
            coordinator.confirmDeleteWorktree(renamedTarget, discardChanges = true, deleteBranch = true)
            assertEquals(3, state.value.worktrees.machine(machineId).workspaces.size)
            assertEquals(SpatialWorktreeNoticeKind.Removed, state.value.worktrees.machine(machineId).feedback?.noticeKind)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun wave31StringsAndPluralsMaintainStrictTrilingualParityAndServerBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val required = listOf(
            "spacepro_worktree_toggle",
            "spacepro_worktree_toggle_count",
            "spacepro_worktree_read_only_tag",
            "spacepro_worktree_launch_agent",
            "spacepro_worktree_new_cta",
            "spacepro_worktree_rename_cta",
            "spacepro_worktree_delete_cta",
            "spacepro_worktree_check_status",
            "spacepro_worktree_delete_discard_toggle",
            "spacepro_worktree_delete_branch_toggle",
            "spacepro_worktree_delete_confirm_cta",
            "spacepro_worktree_create_submit",
            "spacepro_worktree_err_outdated",
            "spacepro_worktree_err_preview_mismatch",
            "spacepro_worktree_err_delete_uncertain",
            "spacepro_worktree_unconfirmed_delete",
            "spacepro_state_on",
            "spacepro_state_off",
        )
        for (name in required) {
            val token = "name=\"$name\""
            assertTrue("Missing $name in en", en.contains(token))
            assertTrue("Missing $name in zh", zh.contains(token))
            assertTrue("Missing $name in ja", ja.contains(token))
        }

        // Strict XML <plurals> parity check across en / zh / ja including spacepro_worktree_dirty_count.
        fun parsePlurals(file: File): Map<String, Map<String, String>> {
            val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
            val result = linkedMapOf<String, Map<String, String>>()
            val nodes = doc.getElementsByTagName("plurals")
            for (i in 0 until nodes.length) {
                val elem = nodes.item(i) as Element
                val items = linkedMapOf<String, String>()
                val itemNodes = elem.getElementsByTagName("item")
                for (j in 0 until itemNodes.length) {
                    val item = itemNodes.item(j) as Element
                    items[item.getAttribute("quantity")] = item.textContent
                }
                result[elem.getAttribute("name")] = items
            }
            return result
        }
        val enPlurals = parsePlurals(File(resRoot, "values/strings.xml"))
        val zhPlurals = parsePlurals(File(resRoot, "values-zh/strings.xml"))
        val jaPlurals = parsePlurals(File(resRoot, "values-ja/strings.xml"))
        assertTrue(enPlurals.containsKey("spacepro_worktree_dirty_count"))
        assertEquals(enPlurals.keys, zhPlurals.keys)
        assertEquals(enPlurals.keys, jaPlurals.keys)
        assertTrue(enPlurals.getValue("spacepro_worktree_dirty_count").keys.containsAll(setOf("one", "other")))
        assertTrue(zhPlurals.getValue("spacepro_worktree_dirty_count").containsKey("other"))
        assertTrue(jaPlurals.getValue("spacepro_worktree_dirty_count").containsKey("other"))

        // Persona server branding parity.
        assertTrue(en.contains("Update this Persona server or computer node to manage worktrees."))
        assertTrue(zh.contains("请更新此 Persona 服务器或电脑节点以管理工作树。"))
        assertTrue(ja.contains("ワークツリーを管理するにはこの Persona サーバーまたはコンピュータノードを更新してください。"))
    }

    @Test
    fun auditHardeningCoversOrphanedReconcileApiNullRetryGateFlipsAccessRecoverySlugParityAndSeqFencing() {
        // P2-5 + Wave 31 post-merge: slugifyBranch matches node WorktreeSlug / web slug rule without 64-char collisions.
        assertEquals("feat-a-b-c", SpatialWorktreeModel.slugifyBranch("feat/a_b.c"))
        assertEquals("feat-n-code", SpatialWorktreeModel.slugifyBranch("Feat/Ünïcode"))
        val longBranchA = "a".repeat(63) + "/feature-one"
        val longBranchB = "a".repeat(63) + "/feature-two"
        assertEquals("a".repeat(63) + "-feature-one", SpatialWorktreeModel.slugifyBranch(longBranchA))
        assertTrue(SpatialWorktreeModel.slugifyBranch(longBranchA) != SpatialWorktreeModel.slugifyBranch(longBranchB))
        assertEquals("hello-world", SpatialWorktreeModel.slugifyBranch("  Hello 🚀 World  "))

        val lock = Any()
        val hubGen = AtomicLong(1L)
        val state = MutableStateFlow(SpatialUiState(machines = listOf(testMachine())))
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val main = mainWs()
        val linked = linkedWs()

        val probeCalls = AtomicInteger(0)
        var catalogRows = listOf(main, linked)
        val slowCatalogRelease = CompletableDeferred<Unit>()
        val slowCatalogStarted = CountDownLatch(1)
        val catalogCalls = AtomicInteger(0)
        val slowSearchRelease = CompletableDeferred<Unit>()
        val slowSearchStarted = CountDownLatch(1)

        val fakeWorktrees = FakeWorktreeManagement().apply {
            onFullAccess = {
                when (probeCalls.incrementAndGet()) {
                    1 -> throw RuntimeException("transient 503")
                    2 -> false // simulates production HttpWorktreeManagement.fullAccess swallowing transport failure
                    else -> true
                }
            }
            onCreate = { _, _ -> WorktreeCreateOutcome.Unknown }
            onSources = { query ->
                if (query == "slow") {
                    slowSearchStarted.countDown()
                    slowSearchRelease.await()
                    WorktreeSources(
                        items = listOf(WorktreeSource(type = "issue", number = 1, title = "Stale", url = "https://github.com/nwverse/persona/issues/1")),
                    )
                } else {
                    WorktreeSources(
                        items = listOf(WorktreeSource(type = "issue", number = 2, title = "Fresh $query", url = "https://github.com/nwverse/persona/issues/2")),
                    )
                }
            }
            onDelete = { del ->
                if (!del.reconcile) {
                    throw RuntimeException("connection dropped after dispatch")
                } else {
                    WorktreeDeletionResult(del.workspaceId, removed = true, state = "removed")
                }
            }
        }
        val fakeService = FakeAgentCreationService(
            onCatalog = {
                val call = catalogCalls.incrementAndGet()
                if (call == 2) {
                    slowCatalogStarted.countDown()
                    slowCatalogRelease.await()
                    AgentWorkspaceCatalog(complete = true, workspaces = listOf(main))
                } else {
                    AgentWorkspaceCatalog(complete = true, workspaces = catalogRows)
                }
            },
            worktrees = fakeWorktrees,
        )
        val nullWorktreesService = FakeAgentCreationService(
            onCatalog = { AgentWorkspaceCatalog(complete = true, workspaces = catalogRows) },
            worktrees = null,
        )
        var activeService: AgentCreationService? = fakeService

        val coordinator = SpatialWorktreesCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeHubScopeLocked = { "hub-1" },
            activeTokenLocked = { "tok" },
            activeHubUrlLocked = { "https://hub.example.test" },
            creationServiceProvider = { activeService },
        )

        try {
            // P2-4 + Wave 31 post-merge: both thrown probe failure AND collapsed false return recover on explicit refresh!
            coordinator.refreshMachineWorktrees(machineId, expectedHubGen = 1L)
            awaitCondition {
                val m = state.value.worktrees.machine(machineId)
                m.loaded && m.access == SpatialWorktreeAccess.ReadOnly && m.accessProbeFailed
            }
            // Start slow catalog #2 (probe #2 returns false = collapsed transport failure); supersede with #3 -> catalogSeq drops stale #2 and probe #3 recovers to Full!
            coordinator.refreshMachineWorktrees(machineId, expectedHubGen = 1L)
            assertTrue(slowCatalogStarted.await(2, TimeUnit.SECONDS))
            awaitCondition { probeCalls.get() >= 2 && !state.value.worktrees.machine(machineId).accessProbeFailed }
            assertEquals(SpatialWorktreeAccess.ReadOnly, state.value.worktrees.machine(machineId).access)
            coordinator.refreshMachineWorktrees(machineId, expectedHubGen = 1L)
            awaitCondition {
                val m = state.value.worktrees.machine(machineId)
                m.access == SpatialWorktreeAccess.Full && !m.accessProbeFailed && m.workspaces.size == 2
            }
            slowCatalogRelease.complete(Unit)
            Thread.sleep(60L)
            assertEquals("Stale catalog #2 must be dropped by catalogSeq", 2, state.value.worktrees.machine(machineId).workspaces.size)

            // searchSeq fencing: slow search superseded by newer search must not overwrite results.
            val mainTarget = SpatialWorktreeModel.targetOf(main)
            coordinator.openCreateWorktree(mainTarget, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.phase == SpatialWorktreeCreatePhase.Ready }
            coordinator.searchWorktreeSources(mainTarget.key, "slow", expectedHubGen = 1L)
            assertTrue(slowSearchStarted.await(2, TimeUnit.SECONDS))
            coordinator.searchWorktreeSources(mainTarget.key, "fast", expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.sources?.firstOrNull()?.number == 2 }
            slowSearchRelease.complete(Unit)
            Thread.sleep(60L)
            assertEquals(2, state.value.worktrees.createBySourceKey[mainTarget.key]?.sources?.single()?.number)

            // P2-2: api == null on retry of locked create intent MUST preserve operationId & lockedRequest in Unknown!
            coordinator.updateCreateDraft(mainTarget.key) { d, _ -> d.copy(branch = "feat/retry-safe") }
            coordinator.submitCreateWorktree(mainTarget.key, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.createBySourceKey[mainTarget.key]?.phase == SpatialWorktreeCreatePhase.Unknown }
            val lockedOpId = state.value.worktrees.createBySourceKey[mainTarget.key]?.operationId
            val lockedReq = state.value.worktrees.createBySourceKey[mainTarget.key]?.lockedRequest
            assertNotNull(lockedOpId)
            assertNotNull(lockedReq)

            activeService = nullWorktreesService
            coordinator.submitCreateWorktree(mainTarget.key, expectedHubGen = 1L)
            val afterNullApiRetry = state.value.worktrees.createBySourceKey[mainTarget.key]!!
            assertEquals(SpatialWorktreeCreatePhase.Unknown, afterNullApiRetry.phase)
            assertEquals(lockedOpId, afterNullApiRetry.operationId)
            assertEquals(lockedReq, afterNullApiRetry.lockedRequest)
            assertEquals(SpatialWorktreeErrorKind.Unavailable, afterNullApiRetry.errorKind)

            // P2-3: gate flip while open surfaces Unavailable instead of silent no-op (and keeps create lock!).
            activeService = fakeService
            state.value = state.value.copy(machines = listOf(testMachine(online = false)))
            coordinator.submitCreateWorktree(mainTarget.key, expectedHubGen = 1L)
            val afterOfflineRetry = state.value.worktrees.createBySourceKey[mainTarget.key]!!
            assertEquals(SpatialWorktreeCreatePhase.Unknown, afterOfflineRetry.phase)
            assertEquals(lockedOpId, afterOfflineRetry.operationId)
            assertEquals(SpatialWorktreeErrorKind.Unavailable, afterOfflineRetry.errorKind)

            val linkedTarget = SpatialWorktreeModel.targetOf(linked)
            coordinator.renameWorktree(linkedTarget, "New Name", expectedHubGen = 1L)
            assertEquals(SpatialWorktreeErrorKind.Unavailable, state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.errorKind)
            coordinator.openAndPreviewDeleteWorktree(linkedTarget, expectedHubGen = 1L)
            assertEquals(SpatialWorktreeErrorKind.Unavailable, state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.errorKind)

            // P2-1: dispatched delete whose row vanishes stays reachable via orphanedDispatchedDeletes,
            // then reconciles to Removed and is pruned on the next complete catalog refresh!
            state.value = state.value.copy(machines = listOf(testMachine(online = true)))
            coordinator.closeDeleteWorktree(expectedHubGen = 1L)
            coordinator.openAndPreviewDeleteWorktree(linkedTarget, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.phase == SpatialWorktreeMutationPhase.Ready }
            // Gate flip while delete preview is Ready surfaces Unavailable instead of silent no-op!
            state.value = state.value.copy(machines = listOf(testMachine(online = false)))
            coordinator.confirmDeleteWorktree(linkedTarget, discardChanges = true, deleteBranch = false, expectedHubGen = 1L)
            assertEquals(SpatialWorktreeErrorKind.Unavailable, state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.errorKind)
            assertFalse(state.value.worktrees.mutationByTargetKey[linkedTarget.key]!!.dispatched)

            // Back online -> dispatch delete -> connection drops -> Uncertain.
            state.value = state.value.copy(machines = listOf(testMachine(online = true)))
            coordinator.confirmDeleteWorktree(linkedTarget, discardChanges = true, deleteBranch = false, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.mutationByTargetKey[linkedTarget.key]?.phase == SpatialWorktreeMutationPhase.Uncertain }

            // Complete refresh removes the vanished row from workspaces!
            catalogRows = listOf(main)
            coordinator.refreshMachineWorktrees(machineId, expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.machine(machineId).workspaces.size == 1 }
            val orphans = SpatialWorktreeModel.orphanedDispatchedDeletes(
                machineId = machineId,
                workspaces = state.value.worktrees.machine(machineId).workspaces,
                mutations = state.value.worktrees.mutationByTargetKey,
            )
            assertEquals(1, orphans.size)
            assertEquals(linkedTarget.key, orphans.single().target.key)

            // Reconcile the vanished row -> Removed -> triggers complete refresh -> prunes mutationByTargetKey cleanly!
            coordinator.reconcileDeleteWorktree(linkedTarget, expectedHubGen = 1L)
            awaitCondition { linkedTarget.key !in state.value.worktrees.mutationByTargetKey }
            assertEquals(SpatialWorktreeNoticeKind.Removed, state.value.worktrees.machine(machineId).feedback?.noticeKind)

            // Old hub with worktrees == null stays hard ReadOnly (accessProbeFailed = false).
            activeService = nullWorktreesService
            coordinator.refreshMachineWorktrees("old-hub-machine", expectedHubGen = 1L)
            awaitCondition { state.value.worktrees.machine("old-hub-machine").loaded }
            val oldHubMachine = state.value.worktrees.machine("old-hub-machine")
            assertEquals(SpatialWorktreeAccess.ReadOnly, oldHubMachine.access)
            assertFalse(oldHubMachine.accessProbeFailed)
        } finally {
            scope.cancel()
        }
    }
}
