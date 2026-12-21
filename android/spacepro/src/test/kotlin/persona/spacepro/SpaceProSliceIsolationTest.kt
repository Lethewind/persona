package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Machine
import persona.core.contracts.MachineComputer
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TerminalEvent
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.AgentOperationPreferences
import persona.core.contracts.parseTime
import persona.core.contracts.api.ConnectionState
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.MachineAgentTree
import persona.spacepro.state.OverviewGlance
import persona.spacepro.state.RemoteScreenCredentials
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.RemoteScreenTargets
import persona.spacepro.state.SpatialAgentLifecycleState
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialDeskPresetKind
import persona.spacepro.state.SpatialDeskPresetsModel
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialSessionStreamCoordinator
import persona.spacepro.state.SpatialSwarmBoardModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspacePrefs
import persona.spacepro.state.SpatialWorkspaceSnapshot
import persona.spacepro.state.TerminalSnapshot
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.buildAgentTree
import persona.spacepro.state.toDetachedAgentWindowSlice
import persona.spacepro.state.toOverviewWindowSlice
import persona.spacepro.state.toRemoteScreenWindowSlice
import persona.spacepro.state.toVoiceOrbWindowSlice
import persona.spacepro.ui.QuickSwitchTarget
import persona.spacepro.ui.SpatialQuickSwitcherModel
import persona.spacepro.ui.SpatialWorkbenchModel
import persona.spacepro.ui.workspaceBadgeMeta
import java.time.Instant
import java.time.ZoneOffset
import java.util.Base64
import java.util.concurrent.Callable
import java.util.concurrent.Executors
import kotlin.random.Random

/**
 * Property & invariant tests for Wave 22 high-frequency recomposition and projection isolation:
 * 1. Cross-copy memoization preserves exact object identity (`===`) across 30 Hz terminal, draft, notice & tool churn.
 * 2. Every input dependency mutation (isolated per-input on a freshly warmed baseline) invalidates and matches
 *    an independent naive reference oracle computed directly from raw lists (zero shared memo code).
 * 3. Same-size replacement lists, selection fallback chains, and duplicate-ID first-match consistency (`machineById`
 *    and `buildAgentTree`) are formally verified.
 * 4. Multi-window slices (including `OverviewWindowSlice` under unrelated session renames/updates!) remain equal (`==`).
 * 5. Concurrent multi-thread snapshot readers never observe corrupted or inconsistent projections.
 * 6. `SpatialAppController.terminalSnapshotFlow(sessionKey)` isolates emissions strictly per session.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProSliceIsolationTest {

    private fun buildFixture(): SpatialUiState {
        val machines = (1..8).map { idx ->
            Machine(
                id = "m$idx",
                name = "Mac-$idx",
                online = idx % 3 != 0,
            )
        }
        val sessions = buildList {
            for (i in 1..6) {
                add(
                    Session(
                        machineId = "m1",
                        sessionId = "asst-$i",
                        title = "Assistant $i",
                        assistant = true,
                        updatedAt = "2026-12-19T10:0$i:00Z",
                    ),
                )
            }
            for (i in 1..120) {
                val m = "m${((i - 1) % 8) + 1}"
                val wireState = when (i % 4) {
                    0 -> "needs_you"
                    1 -> "working"
                    2 -> "unread"
                    else -> "idle"
                }
                add(
                    Session(
                        machineId = m,
                        sessionId = "agent-$i",
                        title = "Agent $i",
                        assistant = false,
                        agent = if (i % 2 == 0) "claude" else "codex",
                        cwd = "/work/repo-${i % 5}",
                        state = wireState,
                        updatedAt = "2026-12-19T${10 + (i / 60)}:${"%02d".format(i % 60)}:00Z",
                    ),
                )
            }
        }
        val interactions = (1..24).map { idx ->
            val targetSession = if (idx <= 4) sessions[idx - 1] else sessions[6 + idx]
            Interaction(
                id = "int-$idx",
                machineId = targetSession.machineId,
                sessionId = targetSession.sessionId,
                kind = "approval",
                createdAt = "2026-12-19T11:${"%02d".format(24 - idx)}:00Z",
                mirrorOf = if (idx == 23) "int-1" else null,
                delegating = idx == 24,
            )
        }
        val linkedAgent = sessions[7] // agent-2 (m2, idle/working)
        val openTodo = Todo(
            id = "todo-linked",
            title = "Follow up linked work",
            agents = listOf(TodoAgent(machineId = linkedAgent.machineId, sessionId = linkedAgent.sessionId)),
        )
        return SpatialUiState(
            workspaceMode = WorkspaceMode.Demo,
            machines = machines,
            sessions = sessions,
            pendingInteractions = interactions,
            hubParity = HubParitySnapshot(todos = listOf(openTodo)),
            selectedAssistantSessionKey = sessions[0].key,
            mainAssistantSessionId = sessions[1].sessionId,
            agentLifecycle = SpatialAgentLifecycleState(
                pins = AgentOperationPreferences(sessions = listOf(sessions[8].key.path, sessions[12].key.path)),
            ),
        )
    }

    /** Independent naive reference oracle (zero shared code with `SpatialUiProjectionMemo`). */
    private data class OracleProjections(
        val sessionByKey: Map<SessionKey, Session>,
        val machineById: Map<String, Machine>,
        val actionable: List<Interaction>,
        val actionableBySession: Map<SessionKey, List<Interaction>>,
        val actionableCountBySession: Map<SessionKey, Int>,
        val actionableCountByMachine: Map<String, Int>,
        val assistantNeedsYou: Int,
        val agentNeedsYou: Int,
        val assistantSessions: List<Session>,
        val agentSessions: List<Session>,
        val filteredAgentSessions: List<Session>,
        val agentTree: List<MachineAgentTree>,
        val activeAssistant: Session?,
        val activeConversation: Session?,
    )

    private fun computeNaiveOracle(state: SpatialUiState): OracleProjections {
        val sessionByKey = LinkedHashMap<SessionKey, Session>()
        for (s in state.sessions) sessionByKey.putIfAbsent(s.key, s)
        val machineById = LinkedHashMap<String, Machine>()
        for (m in state.machines) machineById.putIfAbsent(m.id, m)

        val stubKeys = state.sessions.filter(SpatialSwarmBoardModel::isReadOnlySwarmStub).mapTo(HashSet()) { it.key }
        val assistantKeys = state.sessions.filter { it.assistant }.mapTo(HashSet()) { it.key }
        val actionable = state.pendingInteractions
            .filterNot { it.isDisplayMirror || it.isSupervisorHeld || it.sessionKey in stubKeys }
            .sortedBy { parseTime(it.createdAt)?.toEpochMilli() ?: Long.MAX_VALUE }
        val actionableBySession = actionable.groupBy { it.sessionKey }
        val countBySession = actionable.groupingBy { it.sessionKey }.eachCount()
        val countByMachine = actionable.groupingBy { it.sessionKey.machineId }.eachCount()
        val assistantNeedsYou = actionable.count { it.sessionKey in assistantKeys }
        val agentNeedsYou = actionable.count { it.sessionKey !in assistantKeys }

        val assistantSessions = state.sessions
            .filter { it.assistant }
            .sortedByDescending { parseTime(it.updatedAt)?.toEpochMilli() ?: 0L }

        val pinnedPaths = state.agentLifecycle.pins.sessions.toHashSet()
        val removals = state.agentLifecycle.pendingRemovals
        fun needsYou(s: Session): Boolean = s.foldedState == AgentState.NeedsYou || (countBySession[s.key] ?: 0) > 0
        val agentSessions = state.sessions
            .filter {
                !it.assistant &&
                    !it.archived &&
                    it.sourceKind != SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND &&
                    it.key !in removals
            }
            .map { state.agentLifecycle.effectiveSession(it) }
            .sortedWith(
                compareBy<Session>(
                    { !needsYou(it) },
                    { it.key.path !in pinnedPaths },
                    { it.foldedState.priority },
                    { -(parseTime(it.updatedAt)?.toEpochMilli() ?: 0L) },
                ),
            )
        val filtered = agentSessions.filter { s ->
            val mOk = state.selectedMachineFilterId == null || s.machineId == state.selectedMachineFilterId
            val sOk = when (state.agentFilter) {
                AgentQuickFilter.All -> true
                AgentQuickFilter.NeedsYou -> needsYou(s)
                AgentQuickFilter.Working -> s.foldedState == AgentState.Working
            }
            mOk && sOk
        }
        val tree = buildAgentTree(
            machines = state.machines,
            sessions = filtered,
            pinnedSessionPaths = pinnedPaths,
            actionableCountBySession = countBySession,
        )
        val activeAssistant = state.selectedAssistantSessionKey?.let { key -> assistantSessions.firstOrNull { it.key == key } }
            ?: state.mainAssistantSessionId?.let { id -> assistantSessions.firstOrNull { it.sessionId == id } }
            ?: assistantSessions.firstOrNull()
        val inspected = (state.subwindowMode as? persona.spacepro.state.SubwindowMode.AgentInspector)?.sessionKey
            ?.let { key -> state.sessions.firstOrNull { it.key == key } }
        val activeConversation = inspected
            ?: state.activeDictationSessionKey?.let { key -> state.sessions.firstOrNull { it.key == key } }
            ?: activeAssistant

        return OracleProjections(
            sessionByKey = sessionByKey,
            machineById = machineById,
            actionable = actionable,
            actionableBySession = actionableBySession,
            actionableCountBySession = countBySession,
            actionableCountByMachine = countByMachine,
            assistantNeedsYou = assistantNeedsYou,
            agentNeedsYou = agentNeedsYou,
            assistantSessions = assistantSessions,
            agentSessions = agentSessions,
            filteredAgentSessions = filtered,
            agentTree = tree,
            activeAssistant = activeAssistant,
            activeConversation = activeConversation,
        )
    }

    private fun assertMatchesOracle(label: String, state: SpatialUiState) {
        val oracle = computeNaiveOracle(state)
        assertEquals("$label sessionByKey", oracle.sessionByKey, state.sessionByKey)
        assertEquals("$label machineById", oracle.machineById, state.machineById)
        assertEquals("$label actionableInteractions", oracle.actionable, state.actionableInteractions)
        assertEquals("$label actionableBySession", oracle.actionableBySession, state.actionableBySession)
        assertEquals("$label actionableCountBySession", oracle.actionableCountBySession, state.actionableCountBySession)
        assertEquals("$label actionableCountByMachine", oracle.actionableCountByMachine, state.actionableCountByMachine)
        assertEquals("$label assistantNeedsYouCount", oracle.assistantNeedsYou, state.assistantNeedsYouCount)
        assertEquals("$label agentNeedsYouCount", oracle.agentNeedsYou, state.agentNeedsYouCount)
        assertEquals("$label assistantSessions", oracle.assistantSessions, state.assistantSessions)
        assertEquals("$label agentSessions", oracle.agentSessions, state.agentSessions)
        assertEquals("$label filteredAgentSessions", oracle.filteredAgentSessions, state.filteredAgentSessions)
        assertEquals("$label agentTree", oracle.agentTree, state.agentTree)
        assertEquals("$label activeAssistantSession", oracle.activeAssistant, state.activeAssistantSession)
        assertEquals("$label activeConversationSession", oracle.activeConversation, state.activeConversationSession)
    }

    @Test
    fun highFrequencyCopiesReuseExactCachedProjectionsWithoutRecomputation() {
        val base = buildFixture()
        val expectedSessionByKey = base.sessionByKey
        val expectedMachineById = base.machineById
        val expectedActionable = base.actionableInteractions
        val expectedActionableBySession = base.actionableBySession
        val expectedCountBySession = base.actionableCountBySession
        val expectedCountByMachine = base.actionableCountByMachine
        val expectedAssistants = base.assistantSessions
        val expectedAgents = base.agentSessions
        val expectedFiltered = base.filteredAgentSessions
        val expectedTree = base.agentTree
        val expectedActiveAssistant = base.activeAssistantSession
        val expectedRawPendingKeys = base.rawPendingSessionKeys
        val expectedOpenTodoFollowUpIndices = base.openTodoFollowUpIndices
        val expectedFirstOnline = base.firstOnlineMachine
        val expectedFirstScreenSharing = base.firstOnlineScreenSharingMachine
        val expectedOnlineCount = base.onlineMachineCount

        val rng = Random(20261222)
        val agentKeys = base.agentSessions.take(10).map { it.key }
        var cur = base
        var nonNullNoticeCount = 0

        repeat(400) { step ->
            val key = agentKeys[rng.nextInt(agentKeys.size)]
            cur = when (step % 4) {
                0 -> cur.copy(
                    terminalSnapshots = cur.terminalSnapshots + (
                        key to TerminalSnapshot(lines = listOf("frame-$step"), isLive = true)
                    ),
                )
                1 -> cur.copy(drafts = cur.drafts + (key to "draft-$step"))
                2 -> {
                    val notice = if ((step / 4) % 2 == 0) "notice-$step" else null
                    if (notice != null) nonNullNoticeCount++
                    cur.copy(bannerNotice = notice)
                }
                else -> cur.copy(expandedToolGroups = setOf("grp-${step % 5}"))
            }

            assertSame("sessionByKey must reuse cached ref at step $step", expectedSessionByKey, cur.sessionByKey)
            assertSame("machineById must reuse cached ref at step $step", expectedMachineById, cur.machineById)
            assertSame("actionableInteractions must reuse cached ref at step $step", expectedActionable, cur.actionableInteractions)
            assertSame("actionableBySession must reuse cached ref at step $step", expectedActionableBySession, cur.actionableBySession)
            assertSame("actionableCountBySession must reuse cached ref at step $step", expectedCountBySession, cur.actionableCountBySession)
            assertSame("actionableCountByMachine must reuse cached ref at step $step", expectedCountByMachine, cur.actionableCountByMachine)
            assertSame("assistantSessions must reuse cached ref at step $step", expectedAssistants, cur.assistantSessions)
            assertSame("agentSessions must reuse cached ref at step $step", expectedAgents, cur.agentSessions)
            assertSame("filteredAgentSessions must reuse cached ref at step $step", expectedFiltered, cur.filteredAgentSessions)
            assertSame("agentTree must reuse cached ref at step $step", expectedTree, cur.agentTree)
            assertSame("activeAssistantSession must reuse cached ref at step $step", expectedActiveAssistant, cur.activeAssistantSession)
            assertSame("rawPendingSessionKeys must reuse cached ref at step $step", expectedRawPendingKeys, cur.rawPendingSessionKeys)
            assertSame("openTodoFollowUpIndices must reuse cached ref at step $step", expectedOpenTodoFollowUpIndices, cur.openTodoFollowUpIndices)
            assertSame("firstOnlineMachine must reuse cached ref at step $step", expectedFirstOnline, cur.firstOnlineMachine)
            assertSame("firstOnlineScreenSharingMachine must reuse cached ref at step $step", expectedFirstScreenSharing, cur.firstOnlineScreenSharingMachine)
            assertEquals("onlineMachineCount must match at step $step", expectedOnlineCount, cur.onlineMachineCount)
        }
        assertTrue("Notice branch must exercise both non-null and null notices", nonNullNoticeCount > 0)
    }

    @Test
    fun everyIndependentInputMutationInvalidatesAndMatchesNaiveOracle() {
        val sample = buildFixture()
        val targetKey = sample.agentSessions[2].key
        val differentAssistantKey = sample.assistantSessions.first { it.key != sample.activeAssistantSession?.key }.key
        val extraInteraction = Interaction(
            id = "int-new",
            machineId = targetKey.machineId,
            sessionId = targetKey.sessionId,
            kind = "approval",
            createdAt = "2026-12-19T09:00:00Z",
        )
        val extraMachine = Machine(id = "m99", name = "Mac-99", online = true)
        val extraSession = Session(
            machineId = "m1",
            sessionId = "agent-999",
            title = "Brand New Agent",
            assistant = false,
            state = "working",
            updatedAt = "2026-12-19T12:59:00Z",
        )

        val cases: List<Pair<String, (SpatialUiState) -> SpatialUiState>> = listOf(
            "machineFilter" to { it.copy(selectedMachineFilterId = "m2") },
            "agentFilter=Working" to { it.copy(agentFilter = AgentQuickFilter.Working) },
            "agentFilter=NeedsYou" to { it.copy(agentFilter = AgentQuickFilter.NeedsYou) },
            "pendingInteractions+1" to { it.copy(pendingInteractions = it.pendingInteractions + extraInteraction) },
            "pendingInteractions-same-size-replace" to {
                it.copy(pendingInteractions = it.pendingInteractions.dropLast(1) + extraInteraction)
            },
            "machines-only-flip-online" to {
                it.copy(machines = it.machines.map { m -> if (m.id == "m1") m.copy(online = !m.online, name = "Mac-1-Renamed") else m })
            },
            "machines-only-add" to { it.copy(machines = it.machines + extraMachine) },
            "sessions-only-add" to { it.copy(sessions = it.sessions + extraSession) },
            "sessions-same-size-replace" to {
                it.copy(sessions = it.sessions.map { s -> if (s.key == targetKey) s.copy(state = "needs_you", title = "Urgent") else s })
            },
            "pins-replace" to {
                it.copy(agentLifecycle = it.agentLifecycle.copy(pins = AgentOperationPreferences(sessions = listOf(targetKey.path))))
            },
            "pendingRemovals-add" to {
                it.copy(agentLifecycle = it.agentLifecycle.copy(pendingRemovals = setOf(targetKey)))
            },
            "pendingRenames-add" to {
                it.copy(agentLifecycle = it.agentLifecycle.copy(pendingRenames = mapOf(targetKey to "Renamed Agent Title")))
            },
            "selectedAssistant-different" to { it.copy(selectedAssistantSessionKey = differentAssistantKey) },
            "selectedAssistant-fallback-to-main" to { it.copy(selectedAssistantSessionKey = null) },
            "selectedAssistant-fallback-to-first" to {
                it.copy(selectedAssistantSessionKey = null, mainAssistantSessionId = "non-existent")
            },
            "activeDictationSession" to { it.copy(activeDictationSessionKey = targetKey) },
        )

        cases.forEach { (name, mutate) ->
            // Warm a fresh independent baseline before EACH mutation so sibling invalidations cannot mask missing deps.
            val freshBase = buildFixture()
            assertMatchesOracle("$name baseline", freshBase)
            val beforeAssistant = freshBase.activeAssistantSession

            val mutated = mutate(freshBase)
            assertNotEquals("$name must actually alter state", freshBase, mutated)
            if (name.startsWith("selectedAssistant")) {
                assertNotEquals("$name must change activeAssistantSession", beforeAssistant, mutated.activeAssistantSession)
            }
            assertMatchesOracle(name, mutated)
        }
    }

    @Test
    fun duplicateSessionAndMachineKeysAreConsistentAcrossLookupAndAgentTree() {
        val dupKey = SessionKey("m1", "dup")
        val firstSession = Session(machineId = "m1", sessionId = "dup", title = "First", assistant = false)
        val secondSession = Session(machineId = "m1", sessionId = "dup", title = "Second", assistant = false)
        val firstMachine = Machine(id = "m1", name = "First Mac", online = true)
        val secondMachine = Machine(id = "m1", name = "Second Mac", online = false)

        val state = SpatialUiState(
            machines = listOf(firstMachine, secondMachine),
            sessions = listOf(firstSession, secondSession),
        )
        assertEquals("First", state.sessionByKey[dupKey]?.title)
        assertEquals("First Mac", state.machineById["m1"]?.name)
        assertEquals(true, state.machineById["m1"]?.online)
        val treeNode = state.agentTree.single()
        assertEquals("First Mac", treeNode.machineName)
        assertEquals(true, treeNode.online)

        // Reverse order (offline-first duplicate): machineById, default online target lookup, and agentTree all agree.
        val offlineFirstState = SpatialUiState(
            machines = listOf(secondMachine, firstMachine),
            sessions = listOf(firstSession),
        )
        assertEquals("Second Mac", offlineFirstState.machineById["m1"]?.name)
        assertEquals(false, offlineFirstState.machineById["m1"]?.online)
        assertEquals(null, offlineFirstState.machineById.values.firstOrNull { it.online })
        val offlineTreeNode = offlineFirstState.agentTree.single()
        assertEquals("Second Mac", offlineTreeNode.machineName)
        assertEquals(false, offlineTreeNode.online)

        // Mirror & supervisor-held interactions must stay present in rawPendingSessionKeys while excluded from actionable.
        val mirrorKey = SessionKey("m1", "s-mirror")
        val heldKey = SessionKey("m1", "s-held")
        val pendingState = SpatialUiState(
            pendingInteractions = listOf(
                Interaction(id = "i-m", machineId = "m1", sessionId = "s-mirror", kind = "approval", mirrorOf = "orig"),
                Interaction(id = "i-h", machineId = "m1", sessionId = "s-held", kind = "approval", delegating = true),
            ),
        )
        assertTrue(pendingState.actionableInteractions.isEmpty())
        assertTrue(mirrorKey in pendingState.rawPendingSessionKeys)
        assertTrue(heldKey in pendingState.rawPendingSessionKeys)
        assertTrue(pendingState.toDetachedAgentWindowSlice(mirrorKey).hasAnyPendingInteraction)
        assertTrue(pendingState.toDetachedAgentWindowSlice(heldKey).hasAnyPendingInteraction)
    }

    @Test
    fun valueEqualityAndHashCodeRemainTransparentToProjectionMemo() {
        val a = buildFixture()
        val b = buildFixture()
        a.agentTree
        a.actionableBySession
        a.activeAssistantSession
        assertEquals(a, b)
        assertEquals(b, a)
        assertEquals(a.hashCode(), b.hashCode())
    }

    @Test
    fun multiWindowSlicesStayEqualAcrossUnrelatedTerminalsDraftsAndSessionMutations() {
        val base = buildFixture()
        val watchedKey = base.agentSessions[0].key
        val linkedTodoSessionKey = base.hubParity.todos.single().agents.single().key
        val unrelatedKeys = base.agentSessions
            .map { it.key }
            .filter { it != watchedKey && it != linkedTodoSessionKey }
            .take(6)

        val overviewBefore = base.toOverviewWindowSlice()
        val glanceBefore = OverviewGlance.from(overviewBefore, Instant.parse("2026-12-19T12:00:00Z"), ZoneOffset.UTC)
        val remoteBefore = base.toRemoteScreenWindowSlice(boundMachineId = "m1")
        val voiceBefore = base.toVoiceOrbWindowSlice()
        val watchedDetachedBefore = base.toDetachedAgentWindowSlice(watchedKey)

        val rng = Random(20261223)
        var cur = base
        repeat(180) { step ->
            val other = unrelatedKeys[rng.nextInt(unrelatedKeys.size)]
            cur = when (step % 3) {
                0 -> cur.copy(
                    terminalSnapshots = cur.terminalSnapshots + (
                        other to TerminalSnapshot(lines = listOf("line-$step"), isLive = true)
                    ),
                )
                1 -> cur.copy(drafts = cur.drafts + (other to "typing-$step"))
                else -> cur.copy(
                    sessions = cur.sessions.map { s ->
                        if (s.key == other) s.copy(title = "Unrelated Rename $step") else s
                    },
                )
            }
            val stepOverview = cur.toOverviewWindowSlice()
            assertEquals("Overview slice drifted at step $step", overviewBefore, stepOverview)
            assertSame(
                "Overview openTodoFollowUpIndices must preserve set reference across unrelated session churn at step $step",
                overviewBefore.openTodoFollowUpIndices,
                stepOverview.openTodoFollowUpIndices,
            )
            assertEquals(
                "OverviewGlance drifted at step $step",
                glanceBefore,
                OverviewGlance.from(stepOverview, Instant.parse("2026-12-19T12:00:00Z"), ZoneOffset.UTC),
            )
            assertEquals("RemoteScreen slice drifted at step $step", remoteBefore, cur.toRemoteScreenWindowSlice(boundMachineId = "m1"))
            assertEquals("VoiceOrb slice drifted at step $step", voiceBefore, cur.toVoiceOrbWindowSlice())
            assertEquals("Unrelated Detached slice drifted at step $step", watchedDetachedBefore, cur.toDetachedAgentWindowSlice(watchedKey))
        }

        // Updating a todo-linked session's state to Idle (FollowUp) MUST update OverviewWindowSlice.
        val linkedNowIdle = cur.copy(
            sessions = cur.sessions.map { s ->
                if (s.key == linkedTodoSessionKey) s.copy(state = "idle") else s
            },
        )
        val linkedNowWorking = cur.copy(
            sessions = cur.sessions.map { s ->
                if (s.key == linkedTodoSessionKey) s.copy(state = "working") else s
            },
        )
        assertNotEquals(
            "Overview slice must update when a todo-linked session enters/leaves FollowUp",
            linkedNowIdle.toOverviewWindowSlice(),
            linkedNowWorking.toOverviewWindowSlice(),
        )

        // Updating the watched session's own terminal MUST NOT invalidate the parent DetachedAgentWindowSlice
        // (because LiveTerminalPanel subscribes directly to controller.terminalSnapshotFlow(session.key)!).
        val curOverview = cur.toOverviewWindowSlice()
        val watchedUpdated = cur.copy(
            terminalSnapshots = cur.terminalSnapshots + (
                watchedKey to TerminalSnapshot(lines = listOf("watched-frame"), isLive = true)
            ),
        )
        assertEquals(
            "Watched terminal frames must not recompose parent DetachedAgentWindowSlice",
            watchedDetachedBefore,
            watchedUpdated.toDetachedAgentWindowSlice(watchedKey),
        )
        assertEquals(overviewBefore, watchedUpdated.toOverviewWindowSlice())
        assertSame(curOverview.openTodoFollowUpIndices, watchedUpdated.toOverviewWindowSlice().openTodoFollowUpIndices)
    }

    @Test
    fun duplicateTodoIdsAndDuplicateSessionKeysPreserveExactOverviewSemantics() {
        val idleSession = Session(
            machineId = "m1",
            sessionId = "todo-idle",
            title = "Idle Worker",
            state = "idle",
        )
        val workingSession = Session(
            machineId = "m1",
            sessionId = "todo-working",
            title = "Working Worker",
            state = "working",
        )
        // Covers cross-manager duplicate IDs, identical non-null (manager, id), AND both-null (null, id).
        val todos = listOf(
            Todo(
                id = "shared-id-1",
                manager = "mgr-a",
                title = "Manager A FollowUp",
                agents = listOf(TodoAgent(machineId = "m1", sessionId = "todo-idle")),
            ),
            Todo(
                id = "shared-id-1",
                manager = "mgr-b",
                title = "Manager B Active",
                agents = listOf(TodoAgent(machineId = "m1", sessionId = "todo-working")),
            ),
            Todo(
                id = "shared-id-1",
                manager = "mgr-a",
                title = "Manager A Dup Active",
                agents = listOf(TodoAgent(machineId = "m1", sessionId = "todo-working")),
            ),
            Todo(
                id = "null-mgr-dup",
                manager = null,
                title = "Default Mgr FollowUp",
                agents = listOf(TodoAgent(machineId = "m1", sessionId = "todo-idle")),
            ),
            Todo(
                id = "null-mgr-dup",
                manager = null,
                title = "Default Mgr Active",
                agents = listOf(TodoAgent(machineId = "m1", sessionId = "todo-working")),
            ),
        )
        val state = SpatialUiState(
            workspaceMode = WorkspaceMode.Demo,
            machines = listOf(Machine(id = "m1", name = "Mac", online = true)),
            sessions = listOf(idleSession, workingSession),
            hubParity = HubParitySnapshot(todos = todos),
        )
        val now = Instant.parse("2026-12-19T12:00:00Z")
        val glance = OverviewGlance.from(state.toOverviewWindowSlice(), now, ZoneOffset.UTC)
        val byKeyOracle = state.sessions.associateBy(Session::key)
        val oracle = OverviewGlance.followUps(
            todos = state.hubParity.todos,
            today = now.atZone(ZoneOffset.UTC).toLocalDate(),
            zone = ZoneOffset.UTC,
            sessionLookup = byKeyOracle::get,
        )
        assertEquals(oracle.rows, glance.followUps)
        assertEquals(listOf("Manager A FollowUp", "Default Mgr FollowUp"), glance.followUps.map { it.title })

        // Duplicate session keys MUST match historical `sessions.associateBy(Session::key)` last-occurrence semantics in both orders.
        val dupKeyIdle = Session(machineId = "m1", sessionId = "dup-s", title = "Idle First", state = "idle")
        val dupKeyWorking = Session(machineId = "m1", sessionId = "dup-s", title = "Working Last", state = "working")
        val dupTodo = Todo(
            id = "dup-session-todo",
            title = "Dup Session Todo",
            agents = listOf(TodoAgent(machineId = "m1", sessionId = "dup-s")),
        )
        for (orderedSessions in listOf(listOf(dupKeyIdle, dupKeyWorking), listOf(dupKeyWorking, dupKeyIdle))) {
            val dupState = SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(Machine(id = "m1", name = "Mac", online = true)),
                sessions = orderedSessions,
                hubParity = HubParitySnapshot(todos = listOf(dupTodo)),
            )
            val dupGlance = OverviewGlance.from(dupState.toOverviewWindowSlice(), now, ZoneOffset.UTC)
            val dupOracleMap = orderedSessions.associateBy(Session::key)
            val dupOracle = OverviewGlance.followUps(
                todos = listOf(dupTodo),
                today = now.atZone(ZoneOffset.UTC).toLocalDate(),
                zone = ZoneOffset.UTC,
                sessionLookup = dupOracleMap::get,
            )
            assertEquals("Duplicate session order ${orderedSessions.map { it.state }} must match associateBy oracle", dupOracle.rows, dupGlance.followUps)
        }
    }

    @Test
    fun firstOnlineMachineAndRemoteScreenTargetsRespectFirstOccurrenceDeduplication() {
        val m1Offline = Machine(
            id = "m1",
            name = "M1-First-Offline",
            online = false,
            computer = MachineComputer(screenSharing = true),
        )
        val m1OnlineDup = Machine(
            id = "m1",
            name = "M1-Dup-Online",
            online = true,
            computer = MachineComputer(screenSharing = true),
        )
        val m2Online = Machine(id = "m2", name = "M2-Online", online = true)
        val m3ScreenSharing = Machine(
            id = "m3",
            name = "M3-ScreenSharing",
            online = true,
            computer = MachineComputer(screenSharing = true),
        )
        val creds = RemoteScreenCredentials(hubUrl = "https://hub.example", bearerToken = "tok")

        val offlineFirstState = SpatialUiState(
            workspaceMode = WorkspaceMode.Live(
                hubAddress = "https://hub.example",
                hubId = "hub-1",
                connectionState = ConnectionState.Online,
            ),
            machines = listOf(m1Offline, m1OnlineDup, m2Online, m3ScreenSharing),
            remoteScreenCredentials = creds,
            activeRemoteScreenMachineId = "m1",
        )
        assertEquals(m2Online, offlineFirstState.firstOnlineMachine)
        assertEquals(m3ScreenSharing, offlineFirstState.firstOnlineScreenSharingMachine)
        assertEquals(2, offlineFirstState.onlineMachineCount)
        assertEquals("2", workspaceBadgeMeta(offlineFirstState, HubWebDestination.Machines))
        val offlineFirstGlance = OverviewGlance.from(
            offlineFirstState.toOverviewWindowSlice(),
            Instant.parse("2026-12-19T12:00:00Z"),
            ZoneOffset.UTC,
        )
        assertEquals("Overview onlineCount must match deduplicated cockpit count", 2, offlineFirstGlance.onlineCount)
        assertEquals(listOf("m2", "m3", "m1"), offlineFirstGlance.computers.map { it.id })
        val directComputers = OverviewGlance.computers(offlineFirstState.machines, offlineFirstState.hubParity)
        assertEquals(offlineFirstGlance.computers, directComputers)
        val offlineFirstSwitcher = SpatialQuickSwitcherModel.buildEntries(offlineFirstState)
        val machinesWbBadge = offlineFirstSwitcher.first { it.id == "wb:Machines" }.badgeCount
        assertEquals("QuickSwitcher Machines badge must match deduplicated online count", 2, machinesWbBadge)
        val screenTargets = offlineFirstSwitcher
            .mapNotNull { it.target as? QuickSwitchTarget.RemoteScreen }
            .map { it.machine.id }
        assertEquals("QuickSwitcher must skip shadowed duplicate online m1", listOf("m2", "m3"), screenTargets)

        // Machines workbench cards & workspace restore & HubRuntime Remote Screen reconciliation must also use first-occurrence deduplication.
        val cards = SpatialWorkbenchModel.buildMachineCards(
            machines = offlineFirstState.machines,
            sessions = emptyList(),
            parity = offlineFirstState.hubParity,
        )
        assertEquals("Workbench cards must deduplicate machine IDs to prevent duplicate LazyColumn keys", listOf("m2", "m3", "m1"), cards.map { it.machine.id })
        assertEquals("M1-First-Offline", cards.last().machine.name)
        assertEquals(setOf("m2", "m3"), offlineFirstState.onlineMachineIds)
        val savedShadowed = SpatialWorkspaceSnapshot(remoteScreenMachineId = "m1")
        assertNull(
            "Workspace restore must not revive shadowed duplicate online m1",
            SpatialWorkspacePrefs.resolveAvailable(savedShadowed, offlineFirstState),
        )
        val hubRuntime = SpatialHubRuntime()
        val withCachedTarget = offlineFirstState.copy(
            remoteScreenTargets = mapOf(
                "m1" to RemoteScreenTarget(machineId = "m1", machineName = "OldName"),
            ),
            activeRemoteScreenMachineId = "m1",
        )
        val reconciled = synchronized(hubRuntime.hubStorageLock) {
            hubRuntime.reconcileMachinesForRemoteScreenLocked(withCachedTarget, offlineFirstState.machines)
        }
        assertEquals("Reconciled Remote Screen target must use first-occurrence name", "M1-First-Offline", reconciled.remoteScreenTargets["m1"]?.machineName)
        assertNull("Reconciled active Remote Screen must drop offline first-occurrence m1", reconciled.activeRemoteScreenMachineId)

        // Desk presets and snapshot capture must also exclude shadowed duplicate online m1.
        val shadowedSession = Session(machineId = "m1", sessionId = "s-shadow", title = "Shadowed", state = "working")
        val validSessions = (1..4).map { idx ->
            Session(machineId = "m2", sessionId = "s-$idx", title = "Valid-$idx", state = "working")
        }
        val presetState = offlineFirstState.copy(sessions = listOf(shadowedSession) + validSessions)
        val presetPlan = SpatialDeskPresetsModel.planFor(SpatialDeskPresetKind.MultiAgentCommand, presetState)
        assertEquals(
            "MultiAgentCommand preset must skip shadowed m1 and pick cached screen-sharing m3",
            m3ScreenSharing,
            presetPlan.remoteScreenMachine,
        )
        assertTrue(
            "MultiAgentCommand detached agents must exclude shadowed offline m1",
            presetPlan.detachedAgentKeys.none { it.machineId == "m1" },
        )
        val captured = SpatialDeskPresetsModel.captureCurrentSnapshot(
            state = presetState,
            attachedDetachedKeys = listOf(shadowedSession.key) + validSessions.map { it.key },
        )
        assertEquals(
            "Capture must not let shadowed m1 consume a saved detached slot",
            validSessions.map { it.key },
            captured.normalizedDetachedKeys,
        )
        assertSame(offlineFirstState.firstOnlineMachine, offlineFirstState.copy(selectedMachineFilterId = "m2").firstOnlineMachine)
        assertSame(
            offlineFirstState.firstOnlineScreenSharingMachine,
            offlineFirstState.copy(selectedMachineFilterId = "m2").firstOnlineScreenSharingMachine,
        )
        assertNull(
            "Shadowed duplicate online m1 must not override first-occurrence offline m1 in RemoteScreenTargets.resolve",
            RemoteScreenTargets.resolve(offlineFirstState, "m1"),
        )
        assertEquals(
            m1Offline,
            RemoteScreenTargets.machineForRequest(offlineFirstState, "m1"),
        )
        assertEquals(
            "Unbound request must skip shadowed duplicate online m1 and resolve cached screen-sharing m3",
            m3ScreenSharing,
            RemoteScreenTargets.machineForRequest(offlineFirstState, null),
        )
        assertNotNull(RemoteScreenTargets.resolve(offlineFirstState, "m2"))

        val onlineFirstState = SpatialUiState(
            workspaceMode = WorkspaceMode.Live(
                hubAddress = "https://hub.example",
                hubId = "hub-1",
                connectionState = ConnectionState.Online,
            ),
            machines = listOf(m1OnlineDup, m1Offline, m2Online),
            remoteScreenCredentials = creds,
            activeRemoteScreenMachineId = "m1",
        )
        assertEquals(m1OnlineDup, onlineFirstState.firstOnlineMachine)
        assertEquals(m1OnlineDup, onlineFirstState.firstOnlineScreenSharingMachine)
        assertEquals(2, onlineFirstState.onlineMachineCount)
        assertEquals("2", workspaceBadgeMeta(onlineFirstState, HubWebDestination.Machines))
        assertEquals("M1-Dup-Online", RemoteScreenTargets.resolve(onlineFirstState, "m1")?.machineName)
        assertEquals(m1OnlineDup, RemoteScreenTargets.machineForRequest(onlineFirstState, null))
    }

    @Test
    fun cachedLifecyclePinAndMuteMembershipAvoidsLinearScansOnWarmSlices() {
        class CountingList<T>(private val delegate: List<T>) : AbstractList<T>() {
            var elementReads: Int = 0
            override val size: Int get() = delegate.size
            override fun get(index: Int): T {
                elementReads++
                return delegate[index]
            }
        }

        val sessionPinnedAndDirectMuted = Session(
            machineId = "m1",
            sessionId = "s-direct",
            title = "Direct",
            cwd = "/repo/alpha",
            spaceName = "alpha",
            state = "idle",
        )
        val sessionSpaceMuted = Session(
            machineId = "m1",
            sessionId = "s-space",
            title = "SpaceMuted",
            cwd = "/repo/alpha",
            spaceName = "alpha",
            state = "idle",
        )
        val sessionAllowedOverride = Session(
            machineId = "m1",
            sessionId = "s-allowed",
            title = "AllowedOverride",
            cwd = "/repo/alpha",
            spaceName = "alpha",
            state = "idle",
        )
        val sessionClean = Session(
            machineId = "m1",
            sessionId = "s-clean",
            title = "Clean",
            cwd = "/repo/beta",
            spaceName = "beta",
            state = "idle",
        )
        val allSessions = listOf(sessionPinnedAndDirectMuted, sessionSpaceMuted, sessionAllowedOverride, sessionClean)
        val spaceKey = persona.spacepro.state.SpatialAgentLifecycleModel.spacePreferenceKey(sessionSpaceMuted)!!
        val pinsBacking = CountingList((0 until 349).map { "m9/other-$it" } + sessionPinnedAndDirectMuted.key.path)
        val muteSessionsBacking = CountingList((0 until 349).map { "m9/muted-$it" } + sessionPinnedAndDirectMuted.key.path)
        val muteSpacesBacking = CountingList(listOf(spaceKey))
        val muteAllowedBacking = setOf(sessionAllowedOverride.key.path)

        val base = SpatialUiState(
            workspaceMode = WorkspaceMode.Demo,
            machines = listOf(Machine(id = "m1", name = "Mac", online = true)),
            sessions = allSessions,
            agentLifecycle = SpatialAgentLifecycleState(
                pins = AgentOperationPreferences(sessions = pinsBacking),
                mutes = AgentOperationPreferences(
                    spaces = muteSpacesBacking,
                    sessions = muteSessionsBacking,
                    allowed = muteAllowedBacking,
                ),
            ),
        )

        // Exact parity with SpatialAgentLifecycleModel for every mute/pin precedence rule.
        for (s in allSessions) {
            assertEquals(
                "isSessionPinned parity for ${s.sessionId}",
                base.agentLifecycle.isPinned(s),
                base.isSessionPinned(s),
            )
            assertEquals(
                "isSessionMuted parity for ${s.sessionId}",
                base.agentLifecycle.isMuted(s),
                base.isSessionMuted(s),
            )
        }
        assertTrue(base.isSessionPinned(sessionPinnedAndDirectMuted))
        assertTrue(base.isSessionMuted(sessionPinnedAndDirectMuted))
        assertTrue(base.isSessionMuted(sessionSpaceMuted))
        assertTrue(!base.isSessionMuted(sessionAllowedOverride))
        assertTrue(!base.isSessionMuted(sessionClean))

        // Warm detached slices across 30 high-frequency frames must perform ZERO additional list element reads!
        val pinReadsAfterWarm = pinsBacking.elementReads
        val muteReadsAfterWarm = muteSessionsBacking.elementReads
        var cur = base
        repeat(30) { frame ->
            cur = cur.copy(
                terminalSnapshots = cur.terminalSnapshots + (
                    sessionClean.key to TerminalSnapshot(lines = listOf("frame-$frame"), isLive = true)
                ),
            )
            val slice = cur.toDetachedAgentWindowSlice(sessionPinnedAndDirectMuted.key)
            assertTrue(slice.isPinned)
            assertTrue(slice.isMuted)
            assertTrue(cur.isSessionMuted(sessionSpaceMuted))
            assertTrue(!cur.isSessionMuted(sessionAllowedOverride))
        }
        assertEquals("Warm slices must not rescan pins list", pinReadsAfterWarm, pinsBacking.elementReads)
        assertEquals("Warm slices must not rescan mutes list", muteReadsAfterWarm, muteSessionsBacking.elementReads)
    }

    @Test
    fun concurrentReadersAcrossSiblingCopiesAlwaysMatchOracle() {
        val base = buildFixture()
        val variantA = base.copy(selectedMachineFilterId = "m2", agentFilter = AgentQuickFilter.Working)
        val variantB = base.copy(
            pendingInteractions = base.pendingInteractions.drop(1),
            agentLifecycle = base.agentLifecycle.copy(
                pendingRenames = mapOf(base.agentSessions[0].key to "Concurrent Rename"),
            ),
        )
        val oracleBase = computeNaiveOracle(base)
        val oracleA = computeNaiveOracle(variantA)
        val oracleB = computeNaiveOracle(variantB)

        val pool = Executors.newFixedThreadPool(3)
        try {
            val tasks = listOf(
                Callable {
                    repeat(300) {
                        assertEquals(oracleBase.agentTree, base.agentTree)
                        assertEquals(oracleBase.actionableBySession, base.actionableBySession)
                        assertEquals(oracleBase.activeAssistant, base.activeAssistantSession)
                    }
                },
                Callable {
                    repeat(300) {
                        assertEquals(oracleA.agentTree, variantA.agentTree)
                        assertEquals(oracleA.filteredAgentSessions, variantA.filteredAgentSessions)
                    }
                },
                Callable {
                    repeat(300) {
                        assertEquals(oracleB.agentSessions, variantB.agentSessions)
                        assertEquals(oracleB.actionableCountByMachine, variantB.actionableCountByMachine)
                    }
                },
            )
            pool.invokeAll(tasks).forEach { it.get() }
        } finally {
            pool.shutdownNow()
        }
    }

    @Test
    fun terminalSnapshotFlowIsolatesEmissionsStrictlyPerSessionKey() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val controller = SpatialAppController(scope = TestScope(dispatcher))
        val keyA = SessionKey("m1", "agent-a")
        val keyB = SessionKey("m1", "agent-b")

        val emissionsA = mutableListOf<TerminalSnapshot?>()
        val parentSliceEmissionsA = mutableListOf<persona.spacepro.state.DetachedAgentWindowSlice>()
        val collectJob = launch(dispatcher) {
            controller.terminalSnapshotFlow(keyA).take(31).toList(emissionsA)
        }
        val parentSliceJob = launch(dispatcher) {
            controller.state.map { it.toDetachedAgentWindowSlice(keyA) }.distinctUntilChanged().collect {
                parentSliceEmissionsA.add(it)
            }
        }
        advanceUntilIdle()
        assertEquals(1, emissionsA.size)
        assertEquals(1, parentSliceEmissionsA.size)

        // Mutate session B's terminal output & draft: must NOT emit on session A's terminal flow or parent slice.
        controller.applyTerminalEvent(
            TerminalEvent(
                machineId = keyB.machineId,
                sessionId = keyB.sessionId,
                full = true,
                cols = 80,
                rows = 24,
                data = Base64.getEncoder().encodeToString("hello B\r\n".toByteArray()),
            ),
        )
        controller.updateDraft(keyB, "draft on B")
        advanceUntilIdle()
        assertEquals("Unrelated session B churn must not emit on session A terminal flow", 1, emissionsA.size)
        assertEquals("Unrelated session B churn must not emit on session A parent slice", 1, parentSliceEmissionsA.size)

        // Stream 30 watched terminal frames on session A: MUST emit 30 times on terminalSnapshotFlow
        // and ZERO additional times on parent DetachedAgentWindowSlice!
        repeat(30) { frame ->
            controller.applyTerminalEvent(
                TerminalEvent(
                    machineId = keyA.machineId,
                    sessionId = keyA.sessionId,
                    full = true,
                    cols = 80,
                    rows = 24,
                    data = Base64.getEncoder().encodeToString("hello A frame-$frame\r\n".toByteArray()),
                ),
            )
            advanceUntilIdle()
        }
        collectJob.join()
        parentSliceJob.cancel()
        assertEquals(31, emissionsA.size)
        assertEquals("30 watched terminal frames must trigger 0 extra parent DetachedAgentWindowSlice emissions", 1, parentSliceEmissionsA.size)
        assertNotEquals(emissionsA[0], emissionsA.last())
        assertTrue(emissionsA.last()?.lines?.any { it.contains("hello A frame-29") } == true)
    }
}
