package persona.feature.chat

import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertHeightIsAtLeast
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Machine
import persona.core.contracts.PlanInfo
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskProgress
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.AgentHandoff
import persona.core.domain.tasks.HandoffBinding
import persona.core.domain.tasks.HandoffWake
import persona.core.domain.tasks.TasksStore

/**
 * Verifies visual parity between Android's inline chat [AgentHandoffCard] and the bottom Progress tray rows
 * (`TrayProgressRow` and standalone running `RunningEntry.Agent`) aligned with Web PR #51695.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp")
class HandoffAndProgressTrayParityTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private lateinit var scope: CoroutineScope
    private val now = Instant.now()
    private val justNowIso = now.minusSeconds(10).toString()
    private val fiveMinAgoIso = now.minusSeconds(5 * 60).toString()

    @Before
    fun setUp() {
        scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        scope.cancel()
        rule.activity.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE).edit().clear().commit()
    }

    private fun hostFor(
        todos: List<Todo>,
        sessions: List<Session>,
        machines: List<Machine>,
        collaborationRolesEnabled: Boolean = false,
        onOpen: (SessionKey) -> Unit = {},
    ): AssistantTaskHost {
        val api = object : TasksApi {
            override val features: StateFlow<Set<String>> = MutableStateFlow(emptySet())
            override suspend fun todos(): List<Todo> = todos
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun answerTaskStart(todoId: String, choice: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val tasks = TasksStore(api, connection, scope).also {
            it.mainConversation.value = "main"
            it.load("main")
            it.reloadTodos()
        }
        return AssistantTaskHost(
            tasks = tasks,
            conversation = "main",
            sessions = sessions,
            machineName = { id -> machines.firstOrNull { it.id == id }?.name ?: id },
            onOpen = onOpen,
            onError = {},
            say = {},
            sheet = mutableStateOf(null),
            machines = machines,
            collaborationRolesEnabled = collaborationRolesEnabled,
        )
    }

    @Test
    fun handoffCardShowsAvatarEngineChipOfflineDeviceActiveTimeAndFallbackMarks() {
        val onlineMachine = Machine("mac-studio", "Mac Studio", online = true)
        val offlineMachine = Machine("dev-box", "Dev Box", online = false)
        val claudeSession = Session(
            machineId = "mac-studio",
            sessionId = "s-claude",
            title = "Ship Android parity",
            agent = "claude",
            state = "working",
            status = "working",
            activityAt = justNowIso,
            updatedAt = justNowIso,
        )
        val codexOfflineSession = Session(
            machineId = "dev-box",
            sessionId = "s-codex",
            title = "Audit offline node",
            agent = "codex",
            state = "idle",
            status = "idle",
            activityAt = fiveMinAgoIso,
            updatedAt = fiveMinAgoIso,
        )
        val handoffs = listOf(
            AgentHandoff(
                key = "mac-studio/s-claude",
                title = "Ship Android parity",
                wake = HandoffWake.Created,
                machineId = "mac-studio",
                sessionId = "s-claude",
                todoId = "todo-1",
                binding = HandoffBinding(role = "Review", agent = "claude", launcher = null, handle = "review"),
            ),
            AgentHandoff(
                key = "dev-box/s-codex",
                title = "Audit offline node",
                wake = HandoffWake.Active,
                machineId = "dev-box",
                sessionId = "s-codex",
                todoId = "todo-2",
            ),
            AgentHandoff(
                key = "todo:failed",
                title = "Failed launch",
                wake = HandoffWake.Created,
                todoId = "todo-failed",
                failure = "computer offline",
            ),
        )
        val opened = mutableListOf<SessionKey>()
        val host = hostFor(
            todos = emptyList(),
            sessions = listOf(claudeSession, codexOfflineSession),
            machines = listOf(onlineMachine, offlineMachine),
            collaborationRolesEnabled = true,
            onOpen = { opened += it },
        )

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                Column {
                    AgentHandoffCards(handoffs, host)
                }
            }
        }
        rule.waitForIdle()

        rule.onAllNodesWithTag("handoff-avatar", useUnmergedTree = true).assertCountEquals(2)
        rule.onAllNodesWithTag("handoff-mark-fallback", useUnmergedTree = true).assertCountEquals(1)
        rule.onNodeWithText("@Review · Claude Code", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Mac Studio", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("last active just now", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Working", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Codex", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Dev Box · Offline", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("last active 5 min. ago", useUnmergedTree = true).assertIsDisplayed()

        rule.onAllNodesWithTag("handoff-card").assertCountEquals(3)
        rule.onNodeWithText("Ship Android parity", useUnmergedTree = true).performClick()
        assertEquals(listOf(SessionKey("mac-studio", "s-claude")), opened)
    }

    @Test
    fun progressTrayTaskAndStandaloneAgentRowsShowAvatarMetaOfflineDevicePrAndKeepExpandableTouchTargets() {
        val onlineMachine = Machine("mac-studio", "Mac Studio", online = true)
        val offlineMachine = Machine("dev-box", "Dev Box", online = false)
        val claudeWorker = Session(
            machineId = "mac-studio",
            sessionId = "s-task",
            title = "Build worker",
            agent = "claude",
            state = "working",
            status = "working",
            activity = "Running unit tests",
            plan = PlanInfo(done = 1, total = 3, current = "Verify layout"),
            activityAt = justNowIso,
            updatedAt = justNowIso,
        )
        val standaloneCodex = Session(
            machineId = "dev-box",
            sessionId = "s-standalone",
            title = "Standalone Codex",
            agent = "codex",
            state = "working",
            status = "working",
            activity = "Analyzing trace",
            activityAt = fiveMinAgoIso,
            updatedAt = fiveMinAgoIso,
        )
        val taskWithPr = Todo(
            id = "todo-live",
            title = "Align progress tray rows",
            origin = "main",
            createdAt = fiveMinAgoIso,
            updatedAt = justNowIso,
            prUrl = "https://github.com/example/persona/pull/51711",
            agents = listOf(TodoAgent("mac-studio", "s-task", title = "Build worker", agent = "claude", linkedAt = fiveMinAgoIso)),
            supervision = Supervision(progress = TaskProgress(text = "Running unit tests", step = 1, steps = 3, at = justNowIso)),
        )
        val opened = mutableListOf<SessionKey>()
        val host = hostFor(
            todos = listOf(taskWithPr),
            sessions = listOf(claudeWorker, standaloneCodex),
            machines = listOf(onlineMachine, offlineMachine),
            onOpen = { opened += it },
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host = host,
                        state = trayState,
                        requests = emptyList(),
                        inbox = emptyList(),
                        maximumHeight = { 560.dp },
                        busy = false,
                        enabled = true,
                        onApprove = {},
                        onReview = {},
                        onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        val taskRow = rule.onNodeWithTag("assistant-progress-todo:todo-live")
        taskRow.assertIsDisplayed().assertHeightIsAtLeast(Tokens.MinTouch.android)
        rule.onAllNodes(
            hasTestTag("assistant-progress-avatar-todo:todo-live") and hasAnyAncestor(hasTestTag("assistant-progress-todo:todo-live")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
        rule.onAllNodes(
            hasTestTag("assistant-work-spinner") and hasAnyAncestor(hasTestTag("assistant-progress-todo:todo-live")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
        rule.onNode(
            hasText("Claude Code") and hasAnyAncestor(hasTestTag("assistant-progress-meta-todo:todo-live")),
            useUnmergedTree = true,
        ).assertIsDisplayed()
        rule.onNode(
            hasText("Mac Studio") and hasAnyAncestor(hasTestTag("assistant-progress-meta-todo:todo-live")),
            useUnmergedTree = true,
        ).assertIsDisplayed()
        rule.onNode(
            hasText("last active just now") and hasAnyAncestor(hasTestTag("assistant-progress-meta-todo:todo-live")),
            useUnmergedTree = true,
        ).assertIsDisplayed()
        rule.onNodeWithText("PR #51711", useUnmergedTree = true).assertIsDisplayed()

        // Expand RowSteps disclosure in place and confirm it remains functional
        taskRow.performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-row-steps-todo-live").assertIsDisplayed()
        taskRow.performClick()
        rule.waitForIdle()

        // Standalone running Agent row shares the same avatar + metadata line (including offline device)
        val standaloneRow = rule.onNodeWithTag("assistant-agent-s-standalone")
        standaloneRow.assertIsDisplayed().assertHeightIsAtLeast(Tokens.MinTouch.android)
        rule.onAllNodes(
            hasTestTag("assistant-agent-avatar-s-standalone") and hasAnyAncestor(hasTestTag("assistant-agent-s-standalone")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
        rule.onAllNodes(
            hasTestTag("assistant-work-spinner") and hasAnyAncestor(hasTestTag("assistant-agent-s-standalone")),
            useUnmergedTree = true,
        ).assertCountEquals(1)
        rule.onNode(
            hasText("Codex") and hasAnyAncestor(hasTestTag("assistant-agent-meta-s-standalone")),
            useUnmergedTree = true,
        ).assertIsDisplayed()
        rule.onNode(
            hasText("Dev Box · Offline") and hasAnyAncestor(hasTestTag("assistant-agent-meta-s-standalone")),
            useUnmergedTree = true,
        ).assertIsDisplayed()
        rule.onNode(
            hasText("last active 5 min. ago") and hasAnyAncestor(hasTestTag("assistant-agent-meta-s-standalone")),
            useUnmergedTree = true,
        ).assertIsDisplayed()

        standaloneRow.performClick()
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("dev-box", "s-standalone")), opened)
    }
}
