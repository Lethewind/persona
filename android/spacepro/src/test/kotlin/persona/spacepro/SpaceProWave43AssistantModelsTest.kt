package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ModelPick
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.AssistantReadinessFeature
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.ConversationSwitchRequest
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.ExecutionSpec
import persona.core.contracts.api.LastGoodRestore
import persona.core.contracts.api.LastGoodSpec
import persona.core.contracts.api.LauncherDefault
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.api.MODEL_ROLE_LIMIT
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelProfileTierCandidate
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesUnavailable
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ReadinessProbe
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.domain.models.PersonaModelPanel
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.ModelRoleDraftValidation
import persona.spacepro.state.SpatialAssistantModelsCoordinator
import persona.spacepro.state.SpatialAssistantModelsErrorKind
import persona.spacepro.state.SpatialAssistantModelsModel
import persona.spacepro.state.SpatialAssistantModelsNoticeKind
import persona.spacepro.state.SpatialModelRoleDraft
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave43AssistantModelsTest {

    @Test
    fun roleDraftValidation_enforcesServerInvariantsAndSanitizesReadonlyCandidates() {
        val existingView = ModelRolesView(
            revision = 7L,
            defaultRole = "write",
            roles = mapOf(
                SUPERVISE_ROLE to ModelRole(
                    tier = ModelProfileTier(launcher = "claude", model = "claude-sonnet-4-6"),
                    builtIn = true,
                    inherit = true,
                    roleKind = "system",
                ),
                "write" to ModelRole(
                    tier = ModelProfileTier(
                        launcher = "claude",
                        model = "claude-opus-4-6",
                        permissionMode = "bypassPermissions",
                        aliases = listOf("builder"),
                        host = "studio",
                        candidatePolicy = "ordered",
                        candidates = listOf(
                            ModelProfileTierCandidate(
                                launcher = "claude",
                                model = "claude-opus-4-6",
                                permissionMode = "bypassPermissions",
                            ),
                            ModelProfileTierCandidate(
                                launcher = "codex",
                                model = "gpt-5.4",
                                permissionMode = "acceptEdits",
                            ),
                        ),
                    ),
                    roleKind = "worker",
                ),
            ),
        )

        // Role ID regex matches server settings.ValidTierName (^[a-z0-9_-]{1,24}$)
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleId),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                null,
                SpatialModelRoleDraft(id = "BadUpper", launcher = "claude"),
            ),
        )
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleId),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                null,
                SpatialModelRoleDraft(id = "a".repeat(25), launcher = "claude"),
            ),
        )

        // System supervise role invariants
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                SUPERVISE_ROLE,
                SpatialModelRoleDraft(id = "renamed", launcher = "claude"),
            ),
        )
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                SUPERVISE_ROLE,
                SpatialModelRoleDraft(id = SUPERVISE_ROLE, launcher = "claude", isDefault = true),
            ),
        )
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                SUPERVISE_ROLE,
                SpatialModelRoleDraft(id = SUPERVISE_ROLE, launcher = "claude", readonly = true),
            ),
        )
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                SUPERVISE_ROLE,
                SpatialModelRoleDraft(id = SUPERVISE_ROLE, launcher = "claude", alwaysDelegate = true),
            ),
        )
        // Supervise with inherit = true allows blank launcher
        val superviseInherit = SpatialAssistantModelsModel.validateRoleDraft(
            existingView,
            SUPERVISE_ROLE,
            SpatialModelRoleDraft(id = SUPERVISE_ROLE, launcher = "", inherit = true, displayName = "Supervisor"),
        )
        assertTrue(superviseInherit is ModelRoleDraftValidation.Valid)
        val superviseInput = (superviseInherit as ModelRoleDraftValidation.Valid).input
        assertTrue(superviseInput.inherit)
        assertNull(superviseInput.default)

        // Worker cannot inherit
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.SystemRoleConstraint),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                null,
                SpatialModelRoleDraft(id = "worker_1", launcher = "claude", inherit = true),
            ),
        )

        // External launcher blocked (`persona_ext_*`)
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidLauncher),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                null,
                SpatialModelRoleDraft(id = "ext_try", launcher = "persona_ext_custom"),
            ),
        )

        // Multiline description rejected
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.InvalidRoleText),
            SpatialAssistantModelsModel.validateRoleDraft(
                existingView,
                null,
                SpatialModelRoleDraft(id = "notes", launcher = "claude", description = "line1\nline2"),
            ),
        )

        // Editing multi-candidate role with readonly=true keeps candidates[0] synced & strips write permissionMode
        val editedReadonly = SpatialAssistantModelsModel.validateRoleDraft(
            existingView,
            "write",
            SpatialModelRoleDraft(
                id = "write",
                launcher = "codex",
                model = "gpt-5.4",
                effort = "high",
                isDefault = false,
                readonly = true,
                alwaysDelegate = true,
            ),
        )
        assertTrue(editedReadonly is ModelRoleDraftValidation.Valid)
        val savedInput = (editedReadonly as ModelRoleDraftValidation.Valid).input
        assertEquals(7L, savedInput.revision)
        assertEquals(false, savedInput.default)
        assertEquals(true, savedInput.tier.readonly)
        assertEquals("always", savedInput.tier.delegationMode)
        assertNull(savedInput.tier.permissionMode)
        assertEquals(listOf("builder"), savedInput.tier.aliases)
        assertEquals("studio", savedInput.tier.host)
        assertEquals("ordered", savedInput.tier.candidatePolicy)
        assertEquals(2, savedInput.tier.candidates.size)
        assertEquals("codex", savedInput.tier.candidates[0].launcher)
        assertEquals("gpt-5.4", savedInput.tier.candidates[0].model)
        assertNull(savedInput.tier.candidates[0].permissionMode)
        assertNull(savedInput.tier.candidates[1].permissionMode)

        // Custom worker role ceiling (12 non-supervise roles)
        val fullRoles = buildMap {
            put(SUPERVISE_ROLE, ModelRole(builtIn = true, roleKind = "system"))
            repeat(MODEL_ROLE_LIMIT) { idx ->
                put("role_$idx", ModelRole(tier = ModelProfileTier(launcher = "claude"), roleKind = "worker"))
            }
        }
        val fullView = ModelRolesView(revision = 2L, roles = fullRoles)
        assertEquals(
            ModelRoleDraftValidation.Invalid(SpatialAssistantModelsErrorKind.RoleLimitReached),
            SpatialAssistantModelsModel.validateRoleDraft(
                fullView,
                null,
                SpatialModelRoleDraft(id = "overflow", launcher = "claude"),
            ),
        )
    }

    @Test
    fun coordinator_modelPickSwitchIdempotentRetryRolesConflictAndReadiness() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val mainKey = SessionKey("mac-studio", "main-chat")
        val sideKey = SessionKey("mac-studio", "side-chat")
        val initialSessions = listOf(
            Session(
                machineId = "mac-studio",
                sessionId = "main-chat",
                title = "Main Assistant",
                assistant = true,
                launcher = "claude",
                model = "claude-opus-4-6",
                manager = null,
            ),
            Session(
                machineId = "mac-studio",
                sessionId = "side-chat",
                title = "Finance Review",
                assistant = true,
                launcher = "claude",
                model = "claude-sonnet-4-6",
                manager = "finance",
            ),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(
                    hubAddress = "https://hub.example",
                    hubId = "hub-1",
                    connectionState = persona.core.contracts.api.ConnectionState.Online,
                ),
                sessions = initialSessions,
                mainAssistantSessionId = "main-chat",
                selectedAssistantSessionKey = mainKey,
                hubFeatures = setOf(
                    PersonaModelPanel.MODEL_PICK,
                    PersonaModelPanel.PICK_PIN,
                    PersonaModelPanel.SEGMENTS,
                    AssistantReadinessFeature,
                ),
            ),
        )
        val fakeApi = FakeModelsAssistantManagement()
        var currentGen = 10L
        var opSeq = 0
        val coordinator = SpatialAssistantModelsCoordinator(
            hubStorageLock = Any(),
            state = state,
            defaultScope = scope,
            currentGenLocked = { currentGen },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { "tok" },
            activeHubUrlLocked = { "https://hub.example" },
            activeDemoHubLocked = { null },
            idGenerator = { "op-${++opSeq}" },
        ).apply {
            assistantManagementOverride = fakeApi
        }

        // 1. Refresh loads mainAssistantLauncherList, models, lastGood, roles, readiness for default manager (null)
        coordinator.refresh(expectedHubGen = 10L)
        advanceUntilIdle()
        assertTrue(state.value.assistantModels.loaded)
        assertNull(state.value.assistantModels.loadedManager)
        assertEquals(1, fakeApi.mainLauncherListCalls)
        assertEquals(0, fakeApi.sideLauncherListCalls)
        assertEquals(listOf<String?>(null), fakeApi.boundManagers.distinct())
        assertEquals("claude", state.value.assistantModels.selectedLauncherName)
        assertNotNull(state.value.assistantModels.lastGood)
        assertEquals(4L, state.value.assistantModels.rolesView?.revision)
        assertTrue(state.value.assistantModels.readiness?.ready == true)

        // 2. Same-engine pick updates session modelPick + pin + clear
        coordinator.applyModelPick("claude", "claude-sonnet-4-6", "medium", expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsNoticeKind.ModelPickSaved, state.value.assistantModels.feedbackKind)
        assertEquals("claude-sonnet-4-6", state.value.activeAssistantSession?.modelPick?.model)

        coordinator.toggleModelPickPinned(true, expectedHubGen = 10L)
        advanceUntilIdle()
        assertTrue(state.value.activeAssistantSession?.modelPick?.pinned == true)
        assertEquals(SpatialAssistantModelsNoticeKind.ModelPickPinned, state.value.assistantModels.feedbackKind)

        coordinator.clearModelPick(expectedHubGen = 10L)
        advanceUntilIdle()
        assertNull(state.value.activeAssistantSession?.modelPick)
        assertEquals(SpatialAssistantModelsNoticeKind.ModelPickCleared, state.value.assistantModels.feedbackKind)

        // 3. Cross-engine pick prepares pendingSwitch, preserves operationId on retryable error, then succeeds
        coordinator.applyModelPick("codex", "gpt-5.4", "high", expectedHubGen = 10L)
        advanceUntilIdle()
        val pending = state.value.assistantModels.pendingSwitch
        assertNotNull(pending)
        assertEquals("op-1", pending?.request?.operationId)
        assertEquals(3L, pending?.request?.expectedEpoch)

        fakeApi.failNextSwitchWith = HubFailure(HubError.Timeout, "temporary timeout", retryable = true)
        coordinator.confirmPendingSwitch(expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsErrorKind.Offline, state.value.assistantModels.feedbackErrorKind)
        // Pending switch preserved with identical operationId & expectedEpoch for idempotent replay!
        assertEquals("op-1", state.value.assistantModels.pendingSwitch?.request?.operationId)
        assertEquals(3L, state.value.assistantModels.pendingSwitch?.request?.expectedEpoch)

        coordinator.confirmPendingSwitch(expectedHubGen = 10L)
        advanceUntilIdle()
        assertNull(state.value.assistantModels.pendingSwitch)
        assertEquals(SpatialAssistantModelsNoticeKind.SwitchSubmitted, state.value.assistantModels.feedbackKind)
        assertEquals(listOf("op-1", "op-1"), fakeApi.submittedSwitchOpIds)

        // 4. Restore last good model
        coordinator.restoreLastGoodModel(expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsNoticeKind.LastGoodRestored, state.value.assistantModels.feedbackKind)
        assertEquals("claude-sonnet-4-6", state.value.activeAssistantSession?.modelPick?.model)

        // 5. Role conflict triggers automatic refresh while preserving Conflict error feedback
        fakeApi.nextRoleSaveConflict = true
        coordinator.saveModelRole(
            existingId = null,
            draft = SpatialModelRoleDraft(id = "qa", launcher = "codex", model = "gpt-5.4"),
            expectedHubGen = 10L,
        )
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsErrorKind.Conflict, state.value.assistantModels.feedbackErrorKind)
        assertEquals(5L, state.value.assistantModels.rolesView?.revision)

        // Now save succeeds at refreshed revision 5 -> revision 6, then delete succeeds -> revision 7
        coordinator.saveModelRole(
            existingId = null,
            draft = SpatialModelRoleDraft(id = "qa", launcher = "codex", model = "gpt-5.4"),
            expectedHubGen = 10L,
        )
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsNoticeKind.RoleSaved, state.value.assistantModels.feedbackKind)
        assertTrue(state.value.assistantModels.rolesView?.roles?.containsKey("qa") == true)

        coordinator.deleteModelRole("qa", expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsNoticeKind.RoleDeleted, state.value.assistantModels.feedbackKind)
        assertFalse(state.value.assistantModels.rolesView?.roles?.containsKey("qa") == true)

        // 6. Readiness live probe + dismiss/restore
        coordinator.probeReadiness(expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsNoticeKind.ReadinessProbed, state.value.assistantModels.feedbackKind)
        assertEquals(410L, state.value.assistantModels.readiness?.probe?.millis)

        coordinator.setReadinessDismissed(true, expectedHubGen = 10L)
        advanceUntilIdle()
        assertTrue(state.value.assistantModels.readiness?.dismissed == true)
        assertEquals(SpatialAssistantModelsNoticeKind.ReadinessDismissed, state.value.assistantModels.feedbackKind)

        // 7. Switching to non-main finance manager binds forManager("finance"), calls assistantLauncherList,
        // and clears stale roles on ModelRolesUnavailable
        fakeApi.rolesUnavailable = true
        state.value = state.value.copy(selectedAssistantSessionKey = sideKey)
        coordinator.refresh(expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals("finance", state.value.assistantModels.loadedManager)
        assertEquals(1, fakeApi.sideLauncherListCalls)
        assertFalse(state.value.assistantModels.rolesSupported)
        assertNull(state.value.assistantModels.rolesView)
        assertTrue("finance" in fakeApi.boundManagers)

        // 8. Stale launcher models response dropped by monotonic modelsLoadSeq
        val slowGate = CompletableDeferred<LauncherModels?>()
        fakeApi.deferredLauncherModels["claude"] = slowGate
        coordinator.selectLauncher("claude", expectedHubGen = 10L)
        coordinator.selectLauncher("codex", expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals("codex", state.value.assistantModels.selectedLauncherName)
        assertEquals("codex", state.value.assistantModels.selectedLauncherModels?.agent)
        slowGate.complete(LauncherModels(agent = "claude"))
        advanceUntilIdle()
        // Newer codex result MUST remain intact
        assertEquals("codex", state.value.assistantModels.selectedLauncherName)
        assertEquals("codex", state.value.assistantModels.selectedLauncherModels?.agent)

        // 9. Stale hub generation is ignored
        val clearCallsBeforeStale = fakeApi.clearModelPickCalls
        currentGen = 11L
        coordinator.clearModelPick(expectedHubGen = 10L)
        advanceUntilIdle()
        assertEquals(clearCallsBeforeStale, fakeApi.clearModelPickCalls)
        assertNull(state.value.assistantModels.feedbackKind)
    }

    @Test
    fun coordinator_serverExplicitSwitchFallbackAndDemoLifecycle() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val demoSession = Session(
            machineId = "studio-mac",
            sessionId = "demo-main",
            title = "Main Assistant",
            assistant = true,
            launcher = "claude",
            model = "claude-opus-4-6",
        )
        val demoState = SpatialAssistantModelsModel.demoInitialState(
            hubGeneration = 1L,
            activeSession = demoSession,
        )
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                sessions = listOf(demoSession),
                mainAssistantSessionId = "demo-main",
                selectedAssistantSessionKey = demoSession.key,
                assistantModels = demoState,
            ),
        )
        val coordinator = SpatialAssistantModelsCoordinator(
            hubStorageLock = Any(),
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
        )

        // Demo same-engine pick -> pin -> cross-engine switch confirm -> role create/delete -> probe -> dismiss
        coordinator.applyModelPick("claude", "claude-sonnet-4-6", "medium", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals("claude-sonnet-4-6", state.value.activeAssistantSession?.modelPick?.model)

        coordinator.toggleModelPickPinned(true, expectedHubGen = 1L)
        advanceUntilIdle()
        assertTrue(state.value.activeAssistantSession?.modelPick?.pinned == true)

        coordinator.applyModelPick("codex", "gpt-5.4", "high", expectedHubGen = 1L)
        advanceUntilIdle()
        assertNotNull(state.value.assistantModels.pendingSwitch)

        coordinator.confirmPendingSwitch(expectedHubGen = 1L)
        advanceUntilIdle()
        assertNull(state.value.assistantModels.pendingSwitch)
        assertEquals("codex", state.value.activeAssistantSession?.launcher)

        coordinator.saveModelRole(
            existingId = null,
            draft = SpatialModelRoleDraft(id = "planner", launcher = "claude", model = "claude-opus-4-6", readonly = true),
            expectedHubGen = 1L,
        )
        advanceUntilIdle()
        assertTrue(state.value.assistantModels.rolesView?.roles?.containsKey("planner") == true)

        coordinator.deleteModelRole("planner", expectedHubGen = 1L)
        advanceUntilIdle()
        assertFalse(state.value.assistantModels.rolesView?.roles?.containsKey("planner") == true)

        coordinator.probeReadiness(expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantModelsNoticeKind.ReadinessProbed, state.value.assistantModels.feedbackKind)

        coordinator.setReadinessDismissed(true, expectedHubGen = 1L)
        advanceUntilIdle()
        assertTrue(state.value.assistantModels.readiness?.dismissed == true)
    }

    @Test
    fun errorClassification_mapsExplicitSwitchAndRefusals() {
        val explicit = SpatialAssistantModelsModel.classifyError(
            AssistantRefused("explicit_switch_required", "Confirm switch"),
        )
        assertEquals(SpatialAssistantModelsErrorKind.ExplicitSwitchRequired, explicit.first)

        val forbidden = SpatialAssistantModelsModel.classifyError(
            HubFailure(HubError.Server, "Forbidden", status = 403),
        )
        assertEquals(SpatialAssistantModelsErrorKind.Forbidden, forbidden.first)

        val redacted = SpatialAssistantModelsModel.sanitizeDetail("Bearer secret_tok_123 failed\nnext line")
        assertEquals("[redacted] failed next line", redacted)
    }

    private class FakeModelsAssistantManagement : AssistantManagement {
        val boundManagers = mutableListOf<String?>()
        var mainLauncherListCalls = 0
        var sideLauncherListCalls = 0
        var clearModelPickCalls = 0
        var rolesUnavailable = false
        var nextRoleSaveConflict = false
        var failNextSwitchWith: Throwable? = null
        val submittedSwitchOpIds = mutableListOf<String>()
        val deferredLauncherModels = mutableMapOf<String, CompletableDeferred<LauncherModels?>>()
        var rolesView = ModelRolesView(
            revision = 4L,
            defaultRole = "write",
            effectiveDefaultRole = "write",
            roles = mapOf(
                SUPERVISE_ROLE to ModelRole(builtIn = true, inherit = true, roleKind = "system"),
                "write" to ModelRole(tier = ModelProfileTier(launcher = "claude", model = "claude-opus-4-6"), roleKind = "worker"),
            ),
        )

        override fun forManager(manager: String?): AssistantManagement {
            boundManagers += manager
            return this
        }

        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun tasks() = emptyList<persona.core.contracts.api.ScheduledTask>()
        override suspend fun saveTask(task: persona.core.contracts.api.ScheduledTask) = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String) = SessionKey("m", "s")
        override suspend fun freshTask(id: String) = persona.core.contracts.api.ScheduledTask(id = id)
        override suspend fun runs() = emptyList<persona.core.contracts.api.Run>()
        override suspend fun notes() = persona.core.contracts.api.AssistantNotes()
        override suspend fun setNotes(text: String) = Unit
        override suspend fun memory() = emptyList<persona.core.contracts.api.MemoryFile>()
        override suspend fun saveMemory(name: String, content: String) = Unit
        override suspend fun deleteMemory(name: String) = Unit

        override suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean): AssistantLaunchers {
            mainLauncherListCalls++
            return sampleLaunchers()
        }

        override suspend fun assistantLauncherList(machineId: String, refresh: Boolean): AssistantLaunchers {
            sideLauncherListCalls++
            return sampleLaunchers()
        }

        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean): LauncherModels? {
            deferredLauncherModels.remove(launcher)?.let { return it.await() }
            return LauncherModels(
                agent = launcher,
                models = listOf(AgentModel(id = if (launcher == "codex") "gpt-5.4" else "claude-opus-4-6", isDefault = true)),
            )
        }

        override suspend fun setModelPick(session: SessionKey, pick: ModelPick): ModelPick = pick

        override suspend fun setModelPickPinned(session: SessionKey, pinned: Boolean): ModelPick =
            ModelPick(launcher = "claude", model = "claude-sonnet-4-6", effort = "medium", pinned = pinned)

        override suspend fun clearModelPick(session: SessionKey) {
            clearModelPickCalls++
        }

        override suspend fun lastGoodModel(session: SessionKey): LastGoodSpec = LastGoodSpec(
            spec = ExecutionSpec(model = "claude-sonnet-4-6", effort = "medium"),
            launcher = "claude",
            machine = session.machineId,
            at = "2026-12-20T22:00:00Z",
        )

        override suspend fun restoreLastGoodModel(session: SessionKey): LastGoodRestore = LastGoodRestore(
            ok = true,
            modelPick = ModelPick(launcher = "claude", model = "claude-sonnet-4-6", effort = "medium"),
            lastGood = lastGoodModel(session),
        )

        override suspend fun conversationSwitchState(session: SessionKey): ConversationSwitchState =
            ConversationSwitchState(enabled = true, epoch = 3L, supervisionRequired = true)

        override suspend fun submitConversationSwitch(session: SessionKey, request: ConversationSwitchRequest) {
            submittedSwitchOpIds += request.operationId
            failNextSwitchWith?.let { err ->
                failNextSwitchWith = null
                throw err
            }
        }

        override suspend fun modelRoles(): ModelRolesView {
            if (rolesUnavailable) throw ModelRolesUnavailable()
            return rolesView
        }

        override suspend fun saveModelRole(id: String, input: ModelRoleSaveInput): ModelRoleSave {
            if (nextRoleSaveConflict) {
                nextRoleSaveConflict = false
                rolesView = rolesView.copy(revision = rolesView.revision + 1L)
                return ModelRoleSave.Conflict
            }
            val nextRoles = rolesView.roles + (id to ModelRole(tier = input.tier, roleKind = if (id == SUPERVISE_ROLE) "system" else "worker"))
            rolesView = rolesView.copy(revision = rolesView.revision + 1L, roles = nextRoles)
            return ModelRoleSave.Saved(rolesView)
        }

        override suspend fun deleteModelRole(id: String, revision: Long): ModelRoleSave {
            rolesView = rolesView.copy(revision = rolesView.revision + 1L, roles = rolesView.roles - id)
            return ModelRoleSave.Saved(rolesView)
        }

        override suspend fun readiness(probe: Boolean): AssistantReadiness = AssistantReadiness(
            mode = AssistantReadiness.FULL,
            ready = true,
            launcher = "claude",
            probe = if (probe) ReadinessProbe(ok = true, agent = "claude", model = "claude-opus-4-6", millis = 410L) else null,
        )

        override suspend fun dismissReadiness(dismissed: Boolean) = Unit

        private fun sampleLaunchers() = AssistantLaunchers(
            launchers = listOf(
                AgentLauncher(name = "claude", agentType = "claude", assistant = true, supervisionPolicy = true, source = "path"),
                AgentLauncher(name = "codex", agentType = "codex", assistant = true, supervisionPolicy = true, source = "path"),
            ),
            default = LauncherDefault(provider = "claude", model = "claude-opus-4-6", effort = "high"),
        )
    }
}
