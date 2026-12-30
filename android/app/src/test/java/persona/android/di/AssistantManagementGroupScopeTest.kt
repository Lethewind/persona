package persona.android.di

import kotlinx.coroutines.runBlocking
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.contracts.StandingAuthorization
import persona.core.contracts.StandingAuthorizationList
import persona.core.contracts.api.*

class AssistantManagementGroupScopeTest {
    private class Management(
        private val calls: MutableList<String>,
        private val manager: String = "unbound",
    ) : AssistantManagement {
        override fun forManager(manager: String?) = Management(calls, manager ?: "default")
        override suspend fun warm() { calls += "$manager warm" }
        override suspend fun config() = AssistantConfig(machineId = "pro").also { calls += "$manager config" }
        override suspend fun updateConfig(update: AssistantConfigUpdate) =
            AssistantConfig(machineId = requireNotNull(update.machineId)).also { calls += "$manager update ${update.machineId}" }
        override suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean) =
            AssistantLaunchers(default = LauncherDefault(provider = "main-engine", model = "main-model", effort = "high")).also {
                calls += "$manager main $machineId $refresh"
            }
        override suspend fun endConversation(session: SessionKey) { calls += "$manager close ${session.machineId}/${session.sessionId}" }
        override suspend fun runTask(id: String) = SessionKey("pro", id).also { calls += "$manager run $id" }
        override suspend fun tasks() = listOf(
            ScheduledTask(id = "t1", title = "Daily", machineId = "pro", tags = listOf("work", "daily")),
        ).also { calls += "$manager tasks" }
        override suspend fun tasks(tag: String?) = listOf(
            ScheduledTask(id = "t1", title = "Daily", machineId = "pro", tags = listOf("work", "daily")),
        ).also { calls += "$manager tasks tag=$tag" }
        override suspend fun saveTask(task: ScheduledTask) = task.also {
            calls += "$manager saveTask ${task.id} exec=${task.executionMachineId} tags=${task.tags} patch=${task.tagsPatch}"
        }
        override suspend fun patchTask(id: String, patch: ScheduledTaskPatch) = ScheduledTask(
            id = id,
            title = patch.title ?: "Daily",
            machineId = "pro",
            tags = patch.tags ?: listOf("work"),
        ).also { calls += "$manager patchTask $id tags=${patch.tags}" }
        override suspend fun deleteTask(id: String) = error("unused")
        override suspend fun freshTask(id: String) = error("unused")
        override suspend fun runs() = emptyList<Run>()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("unused")
        override suspend fun memory() = emptyList<MemoryFile>()
        override suspend fun saveMemory(name: String, content: String) = error("unused")
        override suspend fun deleteMemory(name: String) = error("unused")
        override suspend fun clearMainConversation(expect: String?) = "archived-$expect".also { calls += "$manager clear $expect" }
        override suspend fun standingAuthorizations(): StandingAuthorizationList {
            calls += "$manager list"
            return StandingAuthorizationList(1, listOf(StandingAuthorization(id = "sa", machineId = "pro"), StandingAuthorization(id = "blank")))
        }
        override suspend fun revokeStandingAuthorization(id: String) { calls += "$manager revoke $id" }
        override suspend fun conversationSwitchState(session: SessionKey): ConversationSwitchState {
            calls += "$manager segments ${session.machineId}/${session.sessionId}"
            return ConversationSwitchState(enabled = true, epoch = 7, supervisionRequired = true)
        }
        override suspend fun setModelPickPinned(session: SessionKey, pinned: Boolean) =
            persona.core.contracts.ModelPick("codex", pinned = pinned).also { calls += "$manager pin ${session.machineId}/${session.sessionId} $pinned" }
        override suspend fun pinConversation(session: SessionKey) =
            ConversationPinReceipt(session.sessionId, pinned = true, changed = true).also {
                calls += "$manager convPin ${session.machineId}/${session.sessionId}"
            }
        override suspend fun unpinConversation(session: SessionKey) =
            ConversationPinReceipt(session.sessionId, pinned = false, changed = true).also {
                calls += "$manager convUnpin ${session.machineId}/${session.sessionId}"
            }
        override suspend fun endDirectionAndPin(session: SessionKey) =
            EndAndPinReceipt(session.sessionId, pinned = true, changed = true, ended = true).also {
                calls += "$manager endAndPin ${session.machineId}/${session.sessionId}"
            }
        override suspend fun deliverQuietRelays(session: SessionKey): QuietRelayDeliveryResult {
            calls += "$manager deliverRelays ${session.machineId}/${session.sessionId}"
            return QuietRelayDeliveryResult.Admitted(2)
        }
        override suspend fun submitConversationSwitch(session: SessionKey, request: ConversationSwitchRequest) {
            calls += "$manager switch ${session.machineId}/${session.sessionId} ${request.sourceMachineId}->${request.machineId} ${request.launcher}"
        }
        override suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest): DirectionClearAnswer {
            calls += "$manager clearDir ${session.machineId}/${session.sessionId} req=${request.machineId} op=${request.operationId} epoch=${request.expectedEpoch} tok=${request.confirmationToken}"
            return DirectionClearAnswer.Receipt(
                200,
                DirectionClearReceipt(
                    operationId = request.operationId,
                    epoch = request.expectedEpoch + 1,
                    phase = DirectionClearPhase.Accepted,
                    history = "hist-next",
                    clearFloorAt = "2026-12-30T10:00:00Z",
                    clearFloorSeq = 0,
                ),
            )
        }
        override suspend fun capabilityUsage(window: CapabilityWindow, scene: CapabilityScene): CapabilityUsage {
            calls += "$manager capUsage ${window.wire} ${scene.wire}"
            return CapabilityUsage(window = window, scene = scene, loadingScene = scene)
        }
        override suspend fun capabilityPinning(): CapabilityPinning {
            calls += "$manager capPins"
            return CapabilityPinning()
        }
        override suspend fun updateCapabilityPinning(update: CapabilityPinUpdate): CapabilityPinning {
            calls += "$manager setCapPins"
            return CapabilityPinning()
        }
        override suspend fun toolVisibility(): ToolVisibilityPolicies {
            calls += "$manager toolVis"
            return ToolVisibilityPolicies()
        }
        override suspend fun updateToolVisibility(policies: ToolVisibilityPolicies): ToolVisibilityPolicies {
            calls += "$manager setToolVis"
            return policies
        }
        override suspend fun toolSurface(): ToolSurfaceStatus {
            calls += "$manager toolSurface"
            return ToolSurfaceStatus(ToolSurfaceMode.LEGACY, ToolSurfaceMode.LEGACY, ToolSurfaceSource.DEFAULT)
        }
        override suspend fun updateToolSurface(mode: ToolSurfaceMode, expectedMode: ToolSurfaceMode): ToolSurfaceStatus {
            calls += "$manager setToolSurface ${mode.wire}/${expectedMode.wire}"
            return ToolSurfaceStatus(mode, mode, ToolSurfaceSource.SETTINGS)
        }
        override suspend fun managedMcpServers(): ManagedMcpServers {
            calls += "$manager mcpList"
            return ManagedMcpServers()
        }
        override suspend fun updateManagedMcpServer(update: McpServerUpdate): ManagedMcpServers {
            calls += "$manager setMcp ${update.name}"
            return ManagedMcpServers()
        }
    }

    @Test fun bindingManagerPreservesGroupInputAndOutputTranslationAndLeavesOriginalUnbound() = runBlocking {
        val calls = mutableListOf<String>()
        val grouped = Management(calls).inGroup(GroupNames("g0a1b2c3d"))
        val work = grouped.forManager("work")
        assertEquals("pro~g0a1b2c3d", work.config().machineId)
        assertEquals("pro~g0a1b2c3d", work.updateConfig(AssistantConfigUpdate(machineId = "pro~g0a1b2c3d")).machineId)
        work.endConversation(SessionKey("pro~g0a1b2c3d", "main"))
        assertEquals(SessionKey("pro~g0a1b2c3d", "task"), work.runTask("task"))
        grouped.warm()
        assertEquals(listOf("work config", "work update pro", "work close pro/main", "work run task", "unbound warm"), calls)
    }

    @Test fun mainCatalogPreservesManagerMachineAndRefreshAcrossGroupRouting() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        val catalog = work.mainAssistantLauncherList("pro~g0a1b2c3d", refresh = true)
        assertEquals(LauncherDefault("main-engine", "main-model", "high"), catalog.default)
        assertEquals(listOf("work main pro true"), calls)
    }

    @Test fun theRoutedManagementForwardsTheIndependentMainCatalog() {
        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "mainAssistantLauncherList" })
    }

    @Test fun rebindingDefaultPreservesGroupAndPrimaryGroupRemainsIdentity() = runBlocking {
        val calls = mutableListOf<String>()
        val source = Management(calls)
        assertSame(source, source.inGroup(GroupNames(null)))
        val grouped = source.inGroup(GroupNames("g0a1b2c3d"))
        val work = grouped.forManager("work")
        val default = work.forManager(null)
        assertEquals("pro~g0a1b2c3d", default.config().machineId)
        work.warm()
        default.warm()
        assertEquals(listOf("default config", "work warm", "default warm"), calls)
    }

    // Clear context (#5100): the group's wrapper hands it to its hub for the bound assistant, `expect` as it is (a session id).
    @Test fun clearingTheMainConversationGoesThroughTheGroupForTheBoundManager() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        assertEquals("archived-main-1", work.clearMainConversation("main-1"))
        assertEquals(listOf("work clear main-1"), calls)
    }

    // The routed wrapper the app pairs with (ChatWiringModule) forwards it too: without its own override the app would get
    // the interface's "unavailable" default.
    @Test fun theRoutedManagementForwardsClearingTheMainConversation() {
        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "clearMainConversation" })
    }

    @Test fun standingAuthorizationsTranslateTheMachineAndRevokeTheIdAsGiven() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        val list = work.standingAuthorizations()
        assertEquals(listOf("pro~g0a1b2c3d", ""), list.authorizations.map { it.machineId })
        work.revokeStandingAuthorization("a/b")
        assertEquals(listOf("work list", "work revoke a/b"), calls)
    }

    @Test fun theRoutedManagementForwardsStandingAuthorizations() {
        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "standingAuthorizations" })
        assertTrue(routed.declaredMethods.any { it.name == "revokeStandingAuthorization" })
    }

    @Test fun conversationSwitchTranslatesGroupMachinesAndRoutedManagementForwardsIt() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        val state = work.conversationSwitchState(SessionKey("pro~g0a1b2c3d", "main"))
        assertEquals(ConversationSwitchState(enabled = true, epoch = 7, supervisionRequired = true), state)
        work.submitConversationSwitch(
            SessionKey("pro~g0a1b2c3d", "main"),
            ConversationSwitchRequest("op-1", 7, "pro~g0a1b2c3d", "pro~g0a1b2c3d", "agy"),
        )
        assertEquals(
            listOf("work segments pro/main", "work switch pro/main pro->pro agy"),
            calls,
        )
        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "conversationSwitchState" })
        assertTrue(routed.declaredMethods.any { it.name == "submitConversationSwitch" })
    }

    // A conversation pin reaches the hub with the raw machine, through the group's translation (feature assistant_model_pick_pin).
    @Test fun pinningAPickReachesTheSourceWithTheRawMachine() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        assertTrue(work.setModelPickPinned(SessionKey("pro~g0a1b2c3d", "c1"), true).pinned)
        assertEquals(listOf("work pin pro/c1 true"), calls)
    }

    @Test fun conversationPinsTranslateMachinesPreserveSnapshotFieldsAndForwardThroughRoutedManagement() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        val target = SessionKey("pro~g0a1b2c3d", "chat-1")
        assertTrue(work.pinConversation(target).pinned)
        assertFalse(work.unpinConversation(target).pinned)
        assertTrue(work.endDirectionAndPin(target).ended)
        assertEquals(
            listOf("work convPin pro/chat-1", "work convUnpin pro/chat-1", "work endAndPin pro/chat-1"),
            calls,
        )

        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "pinConversation" })
        assertTrue(routed.declaredMethods.any { it.name == "unpinConversation" })
        assertTrue(routed.declaredMethods.any { it.name == "endDirectionAndPin" })

        val sourceFlow = kotlinx.coroutines.flow.MutableStateFlow(
            AssistantSnapshot(
                mainSession = SessionKey("pro", "main"),
                leaders = listOf("dir-1"),
                conversationOrder = listOf("chat-2"),
                conversationPins = listOf(ConversationPin("chat-1", "pro")),
                conversationPinsSupported = true,
                timelineHighlights = true,
            ),
        )
        var capturedRawPins: List<ConversationPin>? = null
        val sourceConversations = object : AssistantConversations {
            override val assistant = sourceFlow
            override val pinned = kotlinx.coroutines.flow.MutableStateFlow(setOf(SessionKey("pro", "agent-1")))
            override suspend fun refresh() = Unit
            override suspend fun conversationPinsUpdater(): suspend (List<ConversationPin>) -> Unit = { pins ->
                capturedRawPins = pins
            }
            override suspend fun startConversation() = error("unused")
            override suspend fun mainConversationOf(manager: String) = error("unused")
            override suspend fun spaceConversations(space: String) = emptyList<persona.core.contracts.Session>()
            override suspend fun startConversationIn(space: String) = error("unused")
        }
        val scope = kotlinx.coroutines.CoroutineScope(kotlinx.coroutines.SupervisorJob() + kotlinx.coroutines.Dispatchers.Unconfined)
        try {
            val grouped = sourceConversations.inGroup(GroupNames("g0a1b2c3d"), scope)
            val snap = grouped.assistant.value
            assertTrue(snap.conversationPinsSupported)
            assertEquals(listOf(ConversationPin("chat-1", "pro~g0a1b2c3d")), snap.conversationPins)
            assertEquals(listOf("chat-2"), snap.conversationOrder)
            assertEquals(true, snap.timelineHighlights)
            assertEquals(setOf(SessionKey("pro~g0a1b2c3d", "agent-1")), grouped.pinned.value)

            grouped.conversationPinsUpdater()(listOf(ConversationPin("chat-1", "pro~g0a1b2c3d")))
            assertEquals(listOf(ConversationPin("chat-1", "pro")), capturedRawPins)
        } finally {
            scope.coroutineContext[kotlinx.coroutines.Job]?.cancel()
        }
    }

    @Test fun scheduledTaskTagsAndPatchesPassThroughGroupTranslationAndRoutedManagement() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")

        val loaded = work.tasks("work").single()
        assertEquals("pro~g0a1b2c3d", loaded.machineId)
        assertEquals(listOf("work", "daily"), loaded.tags)

        val saved = work.saveTask(
            loaded.copy(executionMachineId = "pro~g0a1b2c3d", tags = emptyList(), tagsPatch = emptyList()),
        )
        assertEquals("pro~g0a1b2c3d", saved.executionMachineId)
        assertEquals(emptyList<String>(), saved.tags)
        assertEquals(emptyList<String>(), saved.tagsPatch)

        val patched = work.patchTask("t1", ScheduledTaskPatch(tags = emptyList()))
        assertEquals("pro~g0a1b2c3d", patched.machineId)
        assertEquals(emptyList<String>(), patched.tags)

        assertEquals(
            listOf(
                "work tasks tag=work",
                "work saveTask t1 exec=pro tags=[] patch=[]",
                "work patchTask t1 tags=[]",
            ),
            calls,
        )

        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "tasks" && it.parameterCount == 2 })
        assertTrue(routed.declaredMethods.any { it.name == "patchTask" })
    }

    @Test fun deliverQuietRelaysTranslatesGroupMachineAndForwardsThroughRoutedManagement() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        val target = SessionKey("pro~g0a1b2c3d", "conv-quiet-1")
        assertEquals(QuietRelayDeliveryResult.Admitted(2), work.deliverQuietRelays(target))
        assertEquals(listOf("work deliverRelays pro/conv-quiet-1"), calls)

        val routed = Class.forName("persona.android.di.RoutedAssistantManagement")
        assertTrue(routed.declaredMethods.any { it.name == "deliverQuietRelays" })
    }

    @Test fun capabilitiesManagementPassesThroughGroupTranslationAndRoutedWrappers() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        work.capabilityUsage(CapabilityWindow.DAYS_30, CapabilityScene.LEADER)
        work.capabilityPinning()
        work.updateCapabilityPinning(CapabilityPinUpdate.ResetAll)
        work.toolVisibility()
        work.updateToolVisibility(ToolVisibilityPolicies())
        work.toolSurface()
        work.updateToolSurface(ToolSurfaceMode.COMPACT, ToolSurfaceMode.LEGACY)
        work.managedMcpServers()
        work.updateManagedMcpServer(McpServerUpdate("fs", McpServerSource.CUSTOM, delete = true))

        assertEquals(
            listOf(
                "work capUsage 30d leader",
                "work capPins",
                "work setCapPins",
                "work toolVis",
                "work setToolVis",
                "work toolSurface",
                "work setToolSurface compact/legacy",
                "work mcpList",
                "work setMcp fs",
            ),
            calls,
        )

        val expected = listOf(
            "capabilityUsage",
            "capabilityPinning",
            "updateCapabilityPinning",
            "toolVisibility",
            "updateToolVisibility",
            "toolSurface",
            "updateToolSurface",
            "managedMcpServers",
            "updateManagedMcpServer",
        )
        for (wrapperName in listOf("persona.android.di.RoutedAssistantManagement", "persona.android.di.SelectedGroupAssistantSettings")) {
            val clazz = Class.forName(wrapperName)
            for (method in expected) {
                assertTrue("$wrapperName must forward $method", clazz.declaredMethods.any { it.name == method })
            }
        }
    }

    @Test fun clearDirectionTranslatesGroupMachineAndForwardsThroughWrappers() = runBlocking {
        val calls = mutableListOf<String>()
        val work = Management(calls).inGroup(GroupNames("g0a1b2c3d")).forManager("work")
        val target = SessionKey("pro~g0a1b2c3d", "dir-1")
        val answer = work.clearDirection(
            target,
            DirectionClearRequest(
                machineId = "pro~g0a1b2c3d",
                operationId = "op-1",
                expectedEpoch = 7,
                confirmationToken = "tok-9",
            ),
        )
        assertTrue(answer is DirectionClearAnswer.Receipt)
        assertEquals(listOf("work clearDir pro/dir-1 req=pro op=op-1 epoch=7 tok=tok-9"), calls)

        for (wrapperName in listOf("persona.android.di.RoutedAssistantManagement", "persona.android.di.SelectedGroupAssistantSettings")) {
            val clazz = Class.forName(wrapperName)
            assertTrue("$wrapperName must forward clearDirection", clazz.declaredMethods.any { it.name == "clearDirection" })
        }
    }
}
