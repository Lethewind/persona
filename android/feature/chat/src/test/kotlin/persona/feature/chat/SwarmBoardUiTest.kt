package persona.feature.chat

import android.content.Context
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionInfo
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.SwarmGoal
import persona.core.contracts.SwarmMember
import persona.core.contracts.SwarmMessage
import persona.core.contracts.SwarmMeta
import persona.core.contracts.SwarmPlan
import persona.core.contracts.SwarmSummary
import persona.core.contracts.SwarmThread
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.SwarmBoardApi
import persona.core.contracts.api.SwarmBoardReadResult
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class SwarmBoardUiTest {
    @get:Rule val rule = createComposeRule()

    private fun sampleState(
        goalTitle: String = "Find pipeline bottlenecks",
        goalLine: String = "Audit end-to-end latency across capture, decode, and render stages to remove frame drops and tighten interaction turnaround times.",
        baselineSeq: Long = 1L,
        baselineReady: Boolean = true,
    ): SwarmBoardUiState {
        val longBody = (1..10).joinToString("\n") { "Detailed finding line $it with diagnostic context" }
        return SwarmBoardUiState(
            present = true,
            active = true,
            machineId = "dev",
            sessionId = "agy2-main",
            latestSeq = 3L,
            baselineSeq = baselineSeq,
            baselineReady = baselineReady,
            swarm = SwarmMeta(swarmId = "main", title = "Latency Deep Dive"),
            plan = SwarmPlan(
                goal = SwarmGoal(title = goalTitle, line = goalLine),
                tasks = mapOf("worker-a" to "Inspect parser hot path"),
                threads = listOf(SwarmThread(id = "t1", title = "Parser", goal = "Reduce parse time", tasks = listOf("worker-a"))),
            ),
            members = listOf(
                SwarmMember(
                    name = "coordinator",
                    role = "coordinator",
                    state = "waiting",
                    appliedModel = "gemini-4-neon-xhigh",
                    sessionId = "agy2-main",
                    machineId = "dev",
                    lastReadSeq = 3L,
                    lastPostSeq = 1L,
                ),
                SwarmMember(
                    name = "worker-a",
                    role = "worker",
                    state = "working",
                    appliedModel = "gemini-4-neon",
                    sessionId = "agy2-worker-a",
                    machineId = "dev",
                    lastReadSeq = 3L,
                    lastPostSeq = 3L,
                ),
            ),
            messages = listOf(
                SwarmMessage(seq = 1, agent = "coordinator", text = "@worker-a start profiling", time = "2026-12-17 01:53:16", kind = "brief"),
                SwarmMessage(seq = 3, agent = "worker-a", text = longBody, time = "2026-12-17 02:01:00"),
            ),
        )
    }

    @Test fun swarmTopBarButtonHidesWhenAbsentAndDistinguishesWorkingWaitingEndedAcrossStyles() {
        var clicks = 0
        val summaryState = mutableStateOf(SwarmSummary(present = false))
        val darkState = mutableStateOf(false)
        val styleState = mutableStateOf(AppStyle.Glass)
        rule.setContent {
            PersonaTheme(darkTheme = darkState.value, style = styleState.value, reduceMotion = true) {
                SwarmTopBarButton(summary = summaryState.value, onClick = { clicks++ })
            }
        }
        // Zero nodes when no Swarm is present.
        rule.onNodeWithTag("swarm-topbar-button").assertDoesNotExist()
        rule.onNodeWithTag("swarm-topbar-dot:working").assertDoesNotExist()
        rule.onNodeWithTag("swarm-topbar-dot:waiting").assertDoesNotExist()
        rule.onNodeWithTag("swarm-topbar-dot:ended").assertDoesNotExist()

        // Active working state in Glass Dark.
        darkState.value = true
        styleState.value = AppStyle.Glass
        summaryState.value = SwarmSummary(
            present = true,
            title = "Latency Deep Dive",
            active = true,
            workerCount = 3,
            workingCount = 2,
            waitingCount = 1,
        )
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed().performClick()
        rule.onNodeWithTag("swarm-topbar-dot:working").assertExists()
        assertEquals(1, clicks)

        // Active waiting state in Brief Light.
        darkState.value = false
        styleState.value = AppStyle.Brief
        summaryState.value = SwarmSummary(
            present = true,
            title = "Latency Deep Dive",
            active = true,
            workerCount = 3,
            workingCount = 0,
            waitingCount = 2,
        )
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed()
        rule.onNodeWithTag("swarm-topbar-dot:waiting").assertExists()
        rule.onNodeWithTag("swarm-topbar-dot:working").assertDoesNotExist()

        // Ended read-only state in Board Dark.
        darkState.value = true
        styleState.value = AppStyle.Board
        summaryState.value = SwarmSummary(
            present = true,
            title = "Latency Deep Dive",
            active = false,
            workerCount = 3,
            workingCount = 0,
            waitingCount = 0,
            stoppedCount = 3,
        )
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed().performClick()
        rule.onNodeWithTag("swarm-topbar-dot:ended").assertExists()
        assertEquals(2, clicks)
    }

    @Test fun chatHeaderMountsSwarmTopBarButtonOnlyWhenPresentAndOpensBoard() {
        val res = ApplicationProvider.getApplicationContext<Context>().resources
        val chatActions = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun info(session: Session) = SessionInfo(sessionId = session.sessionId, cwd = "/repo")
        }
        val chromeState = ChatChromeState(res, chatActions, CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate), {}, {})
        val session = Session(machineId = "dev", sessionId = "agy2-main", title = "Audit", agent = "agy2", state = "working")
        val probeState = mutableStateOf<SwarmProbeState>(SwarmProbeState.Hidden)
        var openedFilter: SwarmBoardFilter? = null

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                ChatHeader(
                    session = session,
                    machine = Machine("dev", "Dev", online = true),
                    sessions = listOf(session),
                    state = chromeState,
                    connection = ConnectionState.Online,
                    readOnly = false,
                    onBack = {},
                    onOpenSession = null,
                    onConnectionDetails = null,
                    onOverlay = {},
                    swarmProbe = probeState.value,
                    onOpenSwarmBoard = { openedFilter = it },
                )
            }
        }

        // Hidden probe emits zero top-bar presence.
        rule.onNodeWithTag("swarm-topbar-button").assertDoesNotExist()

        // Present probe surfaces the native top-bar icon button and opens the board on click.
        probeState.value = SwarmProbeState.Present(
            summary = SwarmSummary(present = true, title = "Latency Deep Dive", active = true, workerCount = 2, workingCount = 1),
        )
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed().performClick()
        rule.onNodeWithTag("swarm-topbar-dot:working").assertExists()
        assertEquals(SwarmBoardFilter.All, openedFilter)
    }

    @Test fun overviewBlockRendersWorkersJumpsWhenSessionKnownAndOpensBoard() {
        var openedFilter: SwarmBoardFilter? = null
        var jumpedKey: SessionKey? = null
        rule.setContent {
            PersonaTheme(darkTheme = false) {
                SwarmOverviewBlock(
                    summary = SwarmSummary(
                        present = true,
                        title = "Latency Deep Dive",
                        active = false,
                        workerCount = 2,
                        stoppedCount = 2,
                    ),
                    members = listOf(
                        SwarmMember(name = "worker-a", role = "worker", state = "stopped", sessionId = "agy2-wa", machineId = "dev"),
                        SwarmMember(name = "worker-b", role = "worker", state = "stopped", sessionId = null),
                    ),
                    boardMachineId = "dev",
                    fallbackMachineId = "dev",
                    currentSessionKey = SessionKey("dev", "agy2-main"),
                    onOpenBoard = { openedFilter = it },
                    onOpenWorkerSession = { jumpedKey = it },
                )
            }
        }
        rule.onNodeWithTag("swarm-overview-worker:worker-a").assertIsDisplayed().performClick()
        assertEquals(SessionKey("dev", "agy2-wa"), jumpedKey)

        rule.onNodeWithTag("swarm-overview-worker:worker-b").assertIsDisplayed().performClick()
        assertEquals(SwarmBoardFilter.Member("worker-b"), openedFilter)

        rule.onNodeWithTag("swarm-overview-open-board").assertIsDisplayed().performClick()
        assertEquals(SwarmBoardFilter.All, openedFilter)
    }

    @Test fun boardFiltersByMemberJumpsToWorkerSessionAndExpandsLongMessageInBriefStyle() {
        var jumpedTo: SessionKey? = null
        val initial = sampleState()

        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Brief) {
                var state by remember { mutableStateOf(initial) }
                val expanded = remember { mutableStateMapOf<Long, Boolean>() }
                LiveSwarmBoardContent(
                    state = state,
                    expandedSeqs = expanded,
                    todayDatePrefix = "2026-12-17",
                    fallbackMachineId = "dev",
                    currentSessionKey = SessionKey("dev", "agy2-main"),
                    onSelectFilter = { next ->
                        state = state.copy(filter = if (state.filter == next) SwarmBoardFilter.All else next)
                    },
                    onClearFilter = { state = state.copy(filter = SwarmBoardFilter.All) },
                    onToggleExpand = { seq -> expanded[seq] = !(expanded[seq] ?: false) },
                    onOpenWorkerSession = { jumpedTo = it },
                )
            }
        }

        // Renders title, streamlined working summary, goal, short same-day time, and expand toggle for long message #3.
        rule.onNodeWithTag("swarm-board-title").assertIsDisplayed()
        rule.onNodeWithTag("swarm-board-workers-summary").assertIsDisplayed()
        rule.onNodeWithText("1 worker (1 working)").assertIsDisplayed()
        rule.onNodeWithText("Find pipeline bottlenecks").assertIsDisplayed()
        rule.onNodeWithText("01:53:16").assertIsDisplayed()
        rule.onNodeWithTag("swarm-plan-goal-toggle").assertIsDisplayed().performClick()
        rule.onNodeWithTag("swarm-message:1").assertIsDisplayed()
        rule.onNodeWithTag("swarm-message:3").assertIsDisplayed()
        rule.onNodeWithTag("swarm-message-toggle:3").assertIsDisplayed().performClick()
        rule.onNodeWithTag("swarm-message-toggle:3").assertIsDisplayed()

        // Selecting worker-a filters out coordinator message #1, shows task brief, and enables child session jump.
        rule.onNodeWithTag("swarm-member-chip:worker-a").performClick()
        rule.onNodeWithTag("swarm-message:1").assertDoesNotExist()
        rule.onNodeWithTag("swarm-message:3").assertIsDisplayed()
        rule.onNodeWithTag("swarm-member-detail:worker-a").assertIsDisplayed()
        rule.onNodeWithText("Inspect parser hot path").assertIsDisplayed()
        rule.onNodeWithTag("swarm-member-open-session:worker-a").assertIsDisplayed().performClick()
        assertEquals(SessionKey("dev", "agy2-worker-a"), jumpedTo)
    }

    @Test fun boardDeduplicatesGoalTitleMatchingBoardTitleAndShowsFloatingJumpPill() {
        var jumped = false
        val unseenState = mutableStateOf(0)
        rule.setContent {
            PersonaTheme(darkTheme = true, style = AppStyle.Glass) {
                LiveSwarmBoardContent(
                    state = sampleState(goalTitle = "Latency Deep Dive", goalLine = "Short summary"),
                    unseenNewCount = unseenState.value,
                    onJumpToLatest = { jumped = true },
                )
            }
        }
        // Goal title identical to board title is omitted while goal line stays visible.
        rule.onNodeWithTag("swarm-plan-goal-title").assertDoesNotExist()
        rule.onNodeWithTag("swarm-plan-goal-line").assertIsDisplayed()
        rule.onNodeWithTag("swarm-board-jump-latest").assertDoesNotExist()

        unseenState.value = 3
        rule.onNodeWithTag("swarm-board-jump-latest").assertIsDisplayed().performClick()
        assertTrue(jumped)
    }

    @Test fun rememberSwarmProbePollsWhileActiveAndStopsOnceEnded() {
        val probeCalls = AtomicInteger(0)
        val responses = ArrayDeque<SwarmBoardReadResult>().apply {
            addLast(
                SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = true,
                        machineId = "dev",
                        swarm = SwarmMeta(swarmId = "s1", title = "Live Audit"),
                        members = listOf(SwarmMember(name = "w1", role = "worker", state = "working")),
                    ),
                ),
            )
            addLast(
                SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = false,
                        machineId = "dev",
                        swarm = SwarmMeta(swarmId = "s1", title = "Live Audit"),
                        members = listOf(SwarmMember(name = "w1", role = "worker", state = "stopped")),
                    ),
                ),
            )
        }
        val api = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean): SwarmBoardReadResult {
                probeCalls.incrementAndGet()
                return if (responses.isNotEmpty()) responses.removeFirst() else SwarmBoardReadResult.Unsupported
            }

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ) = SwarmBoardReadResult.Unsupported
        }

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val probe by rememberSwarmProbe(
                    target = SwarmBoardTarget.SessionTarget(SessionKey("dev", "agy2-live")),
                    api = api,
                    online = true,
                    activePollMillis = 30L,
                )
                (probe as? SwarmProbeState.Present)?.let { present ->
                    SwarmTopBarButton(summary = present.summary, onClick = {})
                }
            }
        }

        rule.waitUntil(timeoutMillis = 5_000L) { probeCalls.get() >= 2 }
        rule.waitForIdle()
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed()
        rule.onNodeWithTag("swarm-topbar-dot:ended").assertExists()
        assertEquals(2, probeCalls.get())
    }

    @Test fun errorStateDisplaysRetryInDarkTheme() {
        var retried = false
        rule.setContent {
            PersonaTheme(darkTheme = true) {
                LiveSwarmBoardContent(
                    state = SwarmBoardUiState(error = "Machine offline"),
                    onRefresh = { retried = true },
                )
            }
        }
        rule.onNodeWithTag("swarm-board-error").assertIsDisplayed()
        rule.onNodeWithText("Retry").performClick()
        assertTrue(retried)
    }

    @Test fun liveSheetPollsIncrementallyWhileActiveAndStopsPollingWhenEnded() {
        val seenSinceSeqs = CopyOnWriteArrayList<Long>()
        val responses = ArrayDeque<SwarmBoardResponse>().apply {
            addLast(
                SwarmBoardResponse(
                    present = true,
                    active = true,
                    machineId = "dev",
                    sessionId = "conv-1",
                    latestSeq = 1L,
                    swarm = SwarmMeta(swarmId = "s1", title = "Assistant Swarm"),
                    members = listOf(
                        SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                        SwarmMember(name = "worker-a", role = "worker", state = "working"),
                    ),
                    messages = listOf(
                        SwarmMessage(seq = 1L, agent = "coordinator", text = "Initial brief", time = "2026-12-17 02:00:00", kind = "brief"),
                    ),
                ),
            )
            addLast(
                SwarmBoardResponse(
                    present = true,
                    active = false,
                    machineId = "dev",
                    sessionId = "conv-1",
                    latestSeq = 2L,
                    swarm = SwarmMeta(swarmId = "s1", title = "Assistant Swarm"),
                    members = listOf(
                        SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                        SwarmMember(name = "worker-a", role = "worker", state = "stopped", killed = true),
                    ),
                    messages = listOf(
                        SwarmMessage(seq = 2L, agent = "worker-a", text = "Completed report", time = "2026-12-17 02:01:00"),
                    ),
                ),
            )
        }
        val fakeApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Unsupported

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ): SwarmBoardReadResult {
                seenSinceSeqs += sinceSeq
                val next = if (responses.isNotEmpty()) responses.removeFirst() else SwarmBoardResponse(
                    present = true,
                    active = false,
                    machineId = "dev",
                    sessionId = "conv-1",
                    latestSeq = 2L,
                    members = listOf(
                        SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                        SwarmMember(name = "worker-a", role = "worker", state = "stopped", killed = true),
                    ),
                    messages = emptyList(),
                )
                return SwarmBoardReadResult.Loaded(next)
            }
        }

        rule.setContent {
            PersonaTheme(darkTheme = false) {
                LiveSwarmBoardSheet(
                    target = SwarmBoardTarget.AssistantTarget(conversationId = "conv-1", machineId = "dev"),
                    api = fakeApi,
                    onDismiss = {},
                    pollIntervalMillis = 40L,
                )
            }
        }

        rule.waitUntil(timeoutMillis = 5_000L) { seenSinceSeqs.size >= 2 }
        rule.waitForIdle()
        rule.onNodeWithTag("swarm-message:1").assertIsDisplayed()
        rule.onNodeWithTag("swarm-message:2").assertIsDisplayed()
        assertEquals(listOf(0L, 1L), seenSinceSeqs.toList())

        // Once active=false, manual refresh still works on demand.
        rule.onNodeWithTag("swarm-board-refresh").performClick()
        rule.waitUntil(timeoutMillis = 5_000L) { seenSinceSeqs.size >= 3 }
        assertEquals(listOf(0L, 1L, 2L), seenSinceSeqs.toList())
    }
}
