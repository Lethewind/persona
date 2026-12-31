package persona.feature.chat

import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performScrollToNode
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
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.PlanInfo
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskProgress
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoPRStatus
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.RunningEntry
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoRestStatus
import persona.core.domain.tasks.TriageStatus

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp")
class AssistantRunningOverviewTrayTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private lateinit var scope: CoroutineScope
    private val nowIso = Instant.now().toString()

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
        onOpen: (SessionKey) -> Unit = {},
        onRetry: ((String) -> Unit)? = null,
    ): AssistantTaskHost {
        val api = object : TasksApi {
            override val features: StateFlow<Set<String>> = MutableStateFlow(emptySet())
            override suspend fun todos(): List<Todo> = todos
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo {
                onRetry?.invoke(todoId)
                return todos.first { it.id == todoId }
            }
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
            machineName = { "Computer" },
            onOpen = onOpen,
            onError = {},
            say = {},
            pending = emptyList(),
            sheet = mutableStateOf(null),
        )
    }

    @Test
    fun `buildRowSteps resolves subtasks, live checklist, raw agent words fallback, and non-expandable rows`() {
        val nowMs = Instant.now().toEpochMilli()
        val staleIso = Instant.ofEpochMilli(nowMs).minusSeconds(60 * 3600L).toString()

        val parent = Todo(id = "parent-1", title = "Ship unified tray", kind = "concern", origin = "main", createdAt = nowIso, updatedAt = nowIso)
        val childDone = Todo(id = "child-done", title = "Design row layout", partOf = "parent-1", origin = "main", doneAt = nowIso, createdAt = nowIso, updatedAt = nowIso)
        val childWorking = Todo(
            id = "child-work",
            title = "Wire disclosure steps",
            partOf = "parent-1",
            origin = "main",
            agents = listOf(TodoAgent("box", "worker-sub", title = "Sub worker", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val childCancelled = Todo(id = "child-cancel", title = "Old approach", partOf = "parent-1", doneAt = nowIso, doneBy = "cancelled", createdAt = nowIso, updatedAt = nowIso)
        val childShelved = Todo(id = "child-shelved", title = "Stale subtask", partOf = "parent-1", origin = "main", createdAt = staleIso, updatedAt = staleIso)

        val checklistTask = Todo(
            id = "task-plan",
            title = "Run migration",
            origin = "main",
            agents = listOf(TodoAgent("box", "worker-plan", title = "Plan worker", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val rawActivityTask = Todo(
            id = "task-raw",
            title = "Verify logs",
            origin = "main",
            agents = listOf(TodoAgent("box", "worker-raw", title = "Raw worker", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val plainTask = Todo(
            id = "task-plain",
            title = "Plain task without details",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        val sessions = mapOf(
            SessionKey("box", "worker-sub") to Session("box", "worker-sub", title = "Sub worker", state = "working", status = "working", activity = "Editing Kotlin files"),
            SessionKey("box", "worker-plan") to Session(
                "box", "worker-plan", title = "Plan worker", state = "working", status = "working",
                plan = PlanInfo(done = 2, total = 5, current = "Verify schema diff"),
                activity = "Running gradle test suite",
            ),
            SessionKey("box", "worker-raw") to Session(
                "box", "worker-raw", title = "Raw worker", state = "working", status = "working",
                activity = "Inspecting traces session_id=ses_abcdef12\nFound 0 errors",
            ),
        )
        val running = listOf(
            RunningEntry.Task(parent, TriageStatus.NotStarted),
            RunningEntry.Task(childWorking, TriageStatus.Working),
            RunningEntry.Task(checklistTask, TriageStatus.Working),
            RunningEntry.Task(rawActivityTask, TriageStatus.Working),
            RunningEntry.Task(plainTask, TriageStatus.NotStarted),
        )
        val allTodos = listOf(parent, childDone, childWorking, childCancelled, childShelved, checklistTask, rawActivityTask, plainTask)
        val roots = runningTrayTaskRoots(running, allTodos)
        assertEquals("parent-1", roots["child-work"])
        assertEquals("parent-1", roots["parent-1"])

        val stepsMap = buildRowSteps(
            running = running,
            allTodos = allTodos,
            lookup = { sessions[it] },
            now = nowMs,
            roots = roots,
        )

        // 1. Parent task folds direct subtasks (done + working), excludes cancelled and off-tray shelved, resolves active subtask's agent
        val parentSteps = stepsMap.getValue("parent-1")
        assertTrue(parentSteps.hasExpandableContent)
        assertEquals(listOf("child-done", "child-work"), parentSteps.steps.map { it.todo.id })
        assertEquals(RowStepCount(1, 2, RowStepCountSource.Subtasks), parentSteps.count)
        assertEquals("Wire disclosure steps", parentSteps.activeSubtaskTitle)
        assertEquals(SessionKey("box", "worker-sub"), parentSteps.primaryAgentKey)
        assertTrue(parentSteps.planItems.isEmpty())

        // 2. Live checklist task (no subtasks) surfaces checklist step, checklist count, and distinct original activity
        val planSteps = stepsMap.getValue("task-plan")
        assertTrue(planSteps.hasExpandableContent)
        assertTrue(planSteps.steps.isEmpty())
        assertEquals(listOf(RowPlanStep("Verify schema diff", RowPlanStepStatus.InProgress)), planSteps.planItems)
        assertEquals(RowStepCount(2, 5, RowStepCountSource.Checklist), planSteps.count)
        assertEquals("Running gradle test suite", planSteps.original)
        assertEquals(SessionKey("box", "worker-plan"), planSteps.primaryAgentKey)

        // 3. Raw agent words fallback strips internal IDs and preserves multi-line readability
        val rawSteps = stepsMap.getValue("task-raw")
        assertTrue(rawSteps.hasExpandableContent)
        assertTrue(rawSteps.steps.isEmpty())
        assertTrue(rawSteps.planItems.isEmpty())
        assertEquals("Inspecting traces\nFound 0 errors", rawSteps.original)
        assertNull(rawSteps.count)

        // 4. Plain task without subtasks, checklist, or agent words is not expandable
        val plainSteps = stepsMap.getValue("task-plain")
        assertFalse(plainSteps.hasExpandableContent)
        assertNull(plainSteps.original)
        assertNull(plainSteps.count)
        assertNull(plainSteps.primaryAgentKey)
    }

    @Test
    fun `unified list removes mode toggle, expands subtasks in place, and triggers open task and agent callbacks`() {
        val openedAgents = mutableListOf<SessionKey>()
        val workerSession = Session(
            machineId = "box",
            sessionId = "worker-1",
            title = "Build worker",
            cwd = "/demo",
            state = "working",
            status = "working",
            activity = "Running unit tests",
            updatedAt = nowIso,
        )
        val standaloneSession = Session(
            machineId = "box",
            sessionId = "standalone-1",
            title = "Inspect logs",
            cwd = "/demo",
            state = "working",
            status = "working",
            activity = "Checking metrics",
            updatedAt = nowIso,
        )
        val concern = Todo(
            id = "concern-1",
            title = "Ship tray unification",
            kind = "concern",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val doneStep = Todo(
            id = "step-done",
            title = "Design row model",
            origin = "main",
            partOf = "concern-1",
            doneAt = nowIso,
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val activeStep = Todo(
            id = "step-active",
            title = "Build Compose disclosure",
            origin = "main",
            partOf = "concern-1",
            createdAt = nowIso,
            updatedAt = nowIso,
            agents = listOf(TodoAgent(machineId = "box", sessionId = "worker-1", title = "Build worker", linkedAt = nowIso)),
            supervision = Supervision(progress = TaskProgress(text = "Wiring disclosure")),
        )
        val externalPr = Todo(
            id = "todo-external",
            title = "Upstream cleanup PR",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
            prUrl = "https://github.com/org/repo/pull/42",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/42", state = "open", review = "required", checkedAt = nowIso),
        )

        val host = hostFor(
            todos = listOf(concern, doneStep, activeStep, externalPr),
            sessions = listOf(workerSession, standaloneSession),
            onOpen = { openedAgents += it },
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()
        assertEquals(AssistantTray.Running, trayState.expanded)

        // No Overview / Details toggle bar exists anymore
        rule.onAllNodesWithTag("assistant-running-mode-toggle").assertCountEquals(0)
        rule.onAllNodesWithText("Overview", useUnmergedTree = true).assertCountEquals(0)
        rule.onAllNodesWithText("Details", useUnmergedTree = true).assertCountEquals(0)

        // Capsule badge and tray header count match the 2 folded top-level rows (1 grouped parent + 1 standalone agent)
        rule.onAllNodes(hasText("2") and hasAnyAncestor(hasTestTag("assistant-entry-running")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNodeWithText("2 items", useUnmergedTree = true).assertIsDisplayed()

        // Parent row folds its subtask into one expandable row with step count and collapsed semantics
        val parentRow = rule.onNodeWithTag("assistant-progress-todo:concern-1")
        parentRow.assertIsDisplayed()
        parentRow.assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Collapsed"))
        rule.onAllNodesWithTag("assistant-progress-todo:step-active").assertCountEquals(0)
        rule.onNodeWithText("Subtasks 1/2 · Working on Build Compose disclosure", useUnmergedTree = true).assertIsDisplayed()

        // Clicking row expands in place and reveals subtask rows + Open task & Agent footer actions
        parentRow.performClick()
        rule.waitForIdle()
        parentRow.assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Expanded"))
        rule.onNodeWithTag("assistant-row-steps-concern-1").assertIsDisplayed()
        rule.onNodeWithTag("assistant-row-step-step-done").performScrollTo().assertIsDisplayed()
        rule.onNodeWithTag("assistant-row-step-step-active").performScrollTo().assertIsDisplayed()

        // Footer Agent button opens the bound session
        rule.onNodeWithTag("assistant-row-open-agent-concern-1").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("box", "worker-1")), openedAgents)

        // Footer Open task button opens task details sheet (parent concern has no direct Agent)
        rule.onNodeWithTag("assistant-row-open-task-concern-1").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(TaskSheet.Task("concern-1"), host.sheet.value)
        host.sheet.value = null

        // Clicking subtask row with an active Agent opens its Agent session directly without popping TaskSheet.Task
        rule.onNodeWithTag("assistant-row-step-step-active").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(null, host.sheet.value)
        assertEquals(listOf(SessionKey("box", "worker-1"), SessionKey("box", "worker-1")), openedAgents)

        // Clicking parent row again collapses the disclosure
        rule.onNodeWithTag("assistant-progress-todo:concern-1").performScrollTo().performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-progress-todo:concern-1")
            .assert(SemanticsMatcher.expectValue(SemanticsProperties.StateDescription, "Collapsed"))
        rule.onAllNodesWithTag("assistant-row-steps-concern-1").assertCountEquals(0)

        // Standalone agent row opens its chat directly
        rule.onNodeWithTag("assistant-agent-standalone-1").performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(
            listOf(SessionKey("box", "worker-1"), SessionKey("box", "worker-1"), SessionKey("box", "standalone-1")),
            openedAgents,
        )

        // Passive open-PR wait remains in the dedicated Parked tray
        rule.onNodeWithTag("assistant-entry-parked").performClick()
        rule.waitForIdle()
        assertEquals(AssistantTray.Parked, trayState.expanded)
        rule.onNodeWithTag("assistant-parked-row-todo-external").assertIsDisplayed()
    }

    @Test
    fun `collapsed row hides raw agent words and checklist text until expanded, while non-expandable row opens directly`() {
        val openedAgents = mutableListOf<SessionKey>()
        val checklistWorker = Session(
            machineId = "box",
            sessionId = "worker-check",
            title = "Checklist worker",
            cwd = "/demo",
            state = "working",
            status = "working",
            plan = PlanInfo(done = 2, total = 4, current = "Verify API payload schema"),
            activity = "Running ./gradlew :feature:chat:testDebugUnitTest",
            updatedAt = nowIso,
        )
        val checklistTask = Todo(
            id = "task-check",
            title = "Align Android tray",
            origin = "main",
            agents = listOf(TodoAgent("box", "worker-check", title = "Checklist worker", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val plainTask = Todo(
            id = "task-direct",
            title = "Draft release announcement",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        val host = hostFor(
            todos = listOf(checklistTask, plainTask),
            sessions = listOf(checklistWorker),
            onOpen = { openedAgents += it },
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 600.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Collapsed row shows only step count ("2/4 done"), NOT raw English checklist or activity text
        rule.onNodeWithText("2/4 done", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("Verify API payload schema", useUnmergedTree = true).assertCountEquals(0)
        rule.onAllNodesWithText("Running ./gradlew :feature:chat:testDebugUnitTest", useUnmergedTree = true).assertCountEquals(0)
        // Progress bar must not duplicate the step count label
        rule.onAllNodesWithText("2 / 4 steps", useUnmergedTree = true).assertCountEquals(0)

        // Clicking expandable row reveals checklist step + Original block + Open task & Agent actions
        rule.onNodeWithTag("assistant-progress-todo:task-check").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-row-steps-task-check").assertIsDisplayed()
        rule.onNodeWithText("Verify API payload schema", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-row-original-task-check").assertIsDisplayed()
        rule.onNodeWithText("Original", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Running ./gradlew :feature:chat:testDebugUnitTest", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-row-open-agent-task-check").performClick()
        rule.waitForIdle()
        assertEquals(listOf(SessionKey("box", "worker-check")), openedAgents)

        // Non-expandable row opens task sheet directly on tap
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-progress-todo:task-direct"))
        rule.onNodeWithTag("assistant-progress-todo:task-direct").performClick()
        rule.waitForIdle()
        assertEquals(TaskSheet.Task("task-direct"), host.sheet.value)
        rule.onAllNodesWithTag("assistant-row-steps-task-direct").assertCountEquals(0)
    }

    @Test
    fun `usage limit row preserves subtitle, continue button, and direct tap to open task`() {
        val retried = mutableListOf<String>()
        val resetsAt = Instant.now().plusSeconds(1800).toString()
        val limitedSession = Session(
            machineId = "box",
            sessionId = "worker-limit",
            title = "Rate-limited worker",
            state = "idle",
            status = "done",
            turnError = "Usage limit reached",
            turnErrorKind = "usage_limit",
            turnErrorResetsAt = resetsAt,
            turnErrorResumes = false,
            updatedAt = nowIso,
        )
        val limitedTask = Todo(
            id = "task-limit",
            title = "Refactor parser",
            origin = "main",
            agents = listOf(TodoAgent("box", "worker-limit", title = "Rate-limited worker", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val openedAgents = mutableListOf<SessionKey>()
        val host = hostFor(
            todos = listOf(limitedTask),
            sessions = listOf(limitedSession),
            onOpen = { openedAgents += it },
            onRetry = { retried += it },
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-tray-usage-limit").assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-continue").assertIsDisplayed().performClick()
        rule.waitForIdle()
        assertEquals(listOf("task-limit"), retried)

        rule.onNodeWithText("Refactor parser", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        assertEquals(null, host.sheet.value)
        assertEquals(listOf(SessionKey("box", "worker-limit")), openedAgents)
    }

    @Test
    fun `buildRunningTrayProjection promotes notStarted and queued parents with active or queued children and keeps UsageLimit unabsorbed`() {
        val nowMs = Instant.now().toEpochMilli()
        val depTask = Todo(id = "dep-base", title = "Build base", origin = "main", createdAt = nowIso, updatedAt = nowIso)

        // 1. Untouched personal parent (details.notStarted) with an active working child
        val nsParentActive = Todo(id = "p-ns-active", title = "Ship mobile release", createdAt = nowIso, updatedAt = nowIso)
        val childUnderNsActive = Todo(
            id = "c-ns-active",
            title = "Run Android smoke test",
            partOf = "p-ns-active",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-ns-active", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        // 2. Untouched personal parent (details.notStarted) with a queued child
        val nsParentQueued = Todo(id = "p-ns-queued", title = "Publish docs", createdAt = nowIso, updatedAt = nowIso)
        val childUnderNsQueued = Todo(
            id = "c-ns-queued",
            title = "Update changelog",
            partOf = "p-ns-queued",
            origin = "main",
            after = listOf("dep-base"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        // 3. Queued parent (details.queued) with an active working child
        val qParentActive = Todo(
            id = "p-q-active",
            title = "Deploy service",
            origin = "main",
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Queued),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val childUnderQActive = Todo(
            id = "c-q-active",
            title = "Verify canary metrics",
            partOf = "p-q-active",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-q-active", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        // 4. UsageLimit parent with a working child — must NOT swallow active child
        val limitParent = Todo(
            id = "p-limit",
            title = "Rate-limited parent",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-limit", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val childUnderLimit = Todo(
            id = "c-under-limit",
            title = "Active child under limit parent",
            partOf = "p-limit",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-child-limit", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        // 5. Normal parent with a UsageLimit child — must NOT swallow UsageLimit child
        val normalParent = Todo(id = "p-normal", title = "Normal parent", origin = "main", createdAt = nowIso, updatedAt = nowIso)
        val limitChild = Todo(
            id = "c-limit",
            title = "Rate-limited child",
            partOf = "p-normal",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-limit-child", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        val resetsAt = Instant.now().plusSeconds(1800).toString()
        val sessions = mapOf(
            SessionKey("box", "w-ns-active") to Session("box", "w-ns-active", title = "Smoke", state = "working", status = "working", updatedAt = nowIso),
            SessionKey("box", "w-q-active") to Session("box", "w-q-active", title = "Canary", state = "working", status = "working", updatedAt = nowIso),
            SessionKey("box", "w-limit") to Session("box", "w-limit", title = "Limit", state = "idle", status = "done", turnError = "Limit", turnErrorKind = "usage_limit", turnErrorResetsAt = resetsAt, updatedAt = nowIso),
            SessionKey("box", "w-child-limit") to Session("box", "w-child-limit", title = "Child", state = "working", status = "working", updatedAt = nowIso),
            SessionKey("box", "w-limit-child") to Session("box", "w-limit-child", title = "Limit child", state = "idle", status = "done", turnError = "Limit", turnErrorKind = "usage_limit", turnErrorResetsAt = resetsAt, updatedAt = nowIso),
        )
        val allTodos = listOf(
            depTask,
            nsParentActive, childUnderNsActive,
            nsParentQueued, childUnderNsQueued,
            qParentActive, childUnderQActive,
            limitParent, childUnderLimit,
            normalParent, limitChild,
        )
        val running = listOf(
            RunningEntry.Task(childUnderNsActive, TriageStatus.Working),
            RunningEntry.Task(childUnderQActive, TriageStatus.Working),
            RunningEntry.Task(limitParent, TriageStatus.UsageLimit),
            RunningEntry.Task(childUnderLimit, TriageStatus.Working),
            RunningEntry.Task(normalParent, TriageStatus.Working),
            RunningEntry.Task(limitChild, TriageStatus.UsageLimit),
            RunningEntry.Task(depTask, TriageStatus.NotStarted),
            RunningEntry.Task(nsParentActive, TriageStatus.NotStarted),
            RunningEntry.Task(nsParentQueued, TriageStatus.NotStarted),
            RunningEntry.Task(childUnderNsQueued, TriageStatus.NotStarted),
            RunningEntry.Task(qParentActive, TriageStatus.NotStarted),
        )

        val projection = buildRunningTrayProjection(
            running = running,
            allTodos = allTodos,
            lookup = { sessions[it] },
            now = nowMs,
        )

        val activeIds = projection.active.filterIsInstance<RunningEntry.Task>().map { it.todo.id }
        val queuedIds = projection.queued.map { it.entry.todo.id }
        val notStartedIds = projection.notStarted.map { it.todo.id }

        // Promoted to active: nsParentActive & qParentActive; children folded under them
        assertTrue("nsParentActive must be promoted to active: $activeIds", "p-ns-active" in activeIds)
        assertTrue("qParentActive must be promoted to active: $activeIds", "p-q-active" in activeIds)
        assertFalse("childUnderNsActive must be folded under parent", "c-ns-active" in activeIds)
        assertFalse("childUnderQActive must be folded under parent", "c-q-active" in activeIds)
        assertFalse("nsParentActive must leave notStarted", "p-ns-active" in notStartedIds)
        assertFalse("qParentActive must leave queued", "p-q-active" in queuedIds)

        // Promoted to queued: nsParentQueued inherits child's prerequisite wait and leaves notStarted
        assertEquals(listOf("p-ns-queued"), queuedIds)
        assertEquals(listOf("Build base"), projection.queued.single().waitingOnTitles)
        assertFalse("nsParentQueued must leave notStarted", "p-ns-queued" in notStartedIds)

        // UsageLimit rows neither absorb active children nor get swallowed by parents
        assertEquals("c-under-limit", projection.roots["c-under-limit"])
        assertEquals("c-limit", projection.roots["c-limit"])
        assertTrue("limitParent stays visible in active", "p-limit" in activeIds)
        assertTrue("childUnderLimit stays visible in active", "c-under-limit" in activeIds)
        assertTrue("normalParent stays visible in active", "p-normal" in activeIds)
        assertTrue("limitChild stays visible in active", "c-limit" in activeIds)

        // Projection count equals active.size + queued.size (exact match with rendered top-level rows)
        assertEquals(projection.active.size + projection.queued.size, projection.count)
    }

    @Test
    fun `notStarted parent with active child is promoted to active list with matching capsule and header count`() {
        val worker = Session("box", "w-promo", title = "Promo worker", state = "working", status = "working", activity = "Running tests", updatedAt = nowIso)
        // Untouched personal parent (no origin, no agents -> normally details.notStarted)
        val personalParent = Todo(id = "p-promo", title = "Personal umbrella task", createdAt = nowIso, updatedAt = nowIso)
        val activeChild = Todo(
            id = "c-promo",
            title = "Active implementation step",
            partOf = "p-promo",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-promo", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val host = hostFor(todos = listOf(personalParent, activeChild), sessions = listOf(worker))
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Capsule and header both show 1 (matching the single promoted parent row), never buried under Not started
        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-running")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNodeWithText("1 item", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithTag("assistant-running-not-started-header").assertCountEquals(0)
        rule.onNodeWithTag("assistant-progress-todo:p-promo").assertIsDisplayed()
        rule.onNodeWithText("Subtasks 0/1 · Working on Active implementation step", useUnmergedTree = true).assertIsDisplayed()

        // Tapping promoted parent expands in place to show the active child step
        rule.onNodeWithTag("assistant-progress-todo:p-promo").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-row-step-c-promo").assertIsDisplayed()
    }

    @Test
    fun `usage limit parent never swallows active child subtask in UI`() {
        val resetsAt = Instant.now().plusSeconds(1800).toString()
        val limitSession = Session(
            machineId = "box",
            sessionId = "w-limit-parent",
            title = "Limited worker",
            state = "idle",
            status = "done",
            turnError = "Usage limit reached",
            turnErrorKind = "usage_limit",
            turnErrorResetsAt = resetsAt,
            turnErrorResumes = false,
            updatedAt = nowIso,
        )
        val activeSession = Session(
            machineId = "box",
            sessionId = "w-child-active",
            title = "Active child worker",
            state = "working",
            status = "working",
            activity = "Building APK",
            updatedAt = nowIso,
        )
        val limitParent = Todo(
            id = "p-limit-ui",
            title = "Parent hit limit",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-limit-parent", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val activeChild = Todo(
            id = "c-active-ui",
            title = "Independent active child",
            partOf = "p-limit-ui",
            origin = "main",
            agents = listOf(TodoAgent("box", "w-child-active", linkedAt = nowIso)),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val host = hostFor(todos = listOf(limitParent, activeChild), sessions = listOf(limitSession, activeSession))
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        // Both rows stay visible and counted (2 items)
        rule.onAllNodes(hasText("2") and hasAnyAncestor(hasTestTag("assistant-entry-running")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNodeWithText("2 items", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-usage-limit").assertIsDisplayed()
        rule.onNodeWithTag("assistant-progress-todo:c-active-ui").assertIsDisplayed()
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun `narrow 360dp header stays single line with accessible close button and no clipping`() {
        val worker = Session("box", "w-narrow", title = "Narrow worker", state = "working", status = "working", activity = "Checking UI", updatedAt = nowIso)
        val task = Todo("t-narrow", "Check narrow tray header", origin = "main", agents = listOf(TodoAgent("box", "w-narrow")), createdAt = nowIso, updatedAt = nowIso)
        val host = hostFor(todos = listOf(task), sessions = listOf(worker))
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 500.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        val headerBounds = rule.onNodeWithTag("assistant-tray-header").fetchSemanticsNode().boundsInRoot
        val titleBounds = rule.onNode(hasText("In progress") and hasAnyAncestor(hasTestTag("assistant-tray-header")), useUnmergedTree = true)
            .fetchSemanticsNode().boundsInRoot
        val allBounds = rule.onNodeWithTag("assistant-task-board").fetchSemanticsNode().boundsInRoot
        val closeBounds = rule.onNodeWithTag("assistant-tray-close").fetchSemanticsNode().boundsInRoot
        val minTouchPx = with(rule.density) { Tokens.MinTouch.android.toPx() }

        // Single-line header: title, All button, and close icon share one horizontal row with no overlap
        assertTrue("Header wrapped vertically: title=$titleBounds all=$allBounds close=$closeBounds",
            kotlin.math.abs(titleBounds.center.y - closeBounds.center.y) <= 4f &&
                kotlin.math.abs(allBounds.center.y - closeBounds.center.y) <= 4f)
        assertTrue("Title overlaps All button: title=$titleBounds all=$allBounds", titleBounds.right <= allBounds.left + 1f)
        assertTrue("All button overlaps close button: all=$allBounds close=$closeBounds", allBounds.right <= closeBounds.left + 1f)
        assertTrue("Close button clipped outside header: close=$closeBounds header=$headerBounds", closeBounds.right <= headerBounds.right + 1f)
        assertTrue("Close touch target < 48dp: ${closeBounds.height}px < ${minTouchPx}px", closeBounds.height >= minTouchPx - 1f && closeBounds.width >= minTouchPx - 1f)

        // Clicking close button dismisses the tray
        rule.onNodeWithTag("assistant-tray-close").performClick()
        rule.waitForIdle()
        assertNull(trayState.expanded)
    }

    @Test
    fun `keeps open-PR task with mirror card in dedicated Parked tray`() {
        val groupedMachine = GroupKeys.machine("box", "g12345678")
        val prSession = Session(
            machineId = "box",
            sessionId = "pr-worker",
            title = "PR worker",
            cwd = "/demo",
            state = "idle",
            status = "done",
            updatedAt = nowIso,
        )
        val externalPr = Todo(
            id = "todo-external-mirror",
            title = "External PR with mirror",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
            agents = listOf(TodoAgent(machineId = "box", sessionId = "pr-worker", title = "PR worker", linkedAt = nowIso)),
            prUrl = "https://github.com/org/repo/pull/77",
            prStatus = TodoPRStatus(url = "https://github.com/org/repo/pull/77", state = "open", review = "required", checkedAt = nowIso),
        )
        val mirrorCard = Interaction(
            id = "ix-mirror-ui",
            machineId = groupedMachine,
            sessionId = "pr-worker",
            kind = "permission",
            delegating = false,
            mirrorOf = "ix-source",
            createdAt = nowIso,
        )
        val host = hostFor(todos = listOf(externalPr), sessions = listOf(prSession))
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, listOf(mirrorCard), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-parked")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onNodeWithTag("assistant-entry-parked").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-parked-row-todo-external-mirror").assertIsDisplayed()
    }

    @Test
    fun `renders queued state and prerequisite hints without counting 48h shelved`() {
        val staleIso = Instant.now().minusSeconds(49 * 3600L).toString()
        val workerSession = Session(
            machineId = "box",
            sessionId = "worker-queued-test",
            title = "Backend worker",
            cwd = "/demo",
            state = "working",
            status = "working",
            activity = "Building API",
            updatedAt = nowIso,
        )
        val activeTask = Todo(
            id = "todo-active-q",
            title = "Build API endpoint",
            origin = "main",
            agents = listOf(TodoAgent(machineId = "box", sessionId = "worker-queued-test", title = "Backend worker")),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val queuedAfterTask = Todo(
            id = "todo-queued-after",
            title = "Update Android drawer",
            origin = "main",
            after = listOf("todo-active-q"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val parkedExternalTask = Todo(
            id = "todo-external-q",
            title = "Upstream PR merge",
            origin = "main",
            supervision = Supervision(state = "parked"),
            prStatus = TodoPRStatus(url = "https://example.test/pr/42", state = "open", checks = "passing", review = "required"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val shelvedTask = Todo(
            id = "todo-shelved-q",
            title = "Stale 48h task",
            origin = "main",
            createdAt = staleIso,
            updatedAt = staleIso,
        )

        val host = hostFor(
            todos = listOf(activeTask, queuedAfterTask, parkedExternalTask, shelvedTask),
            sessions = listOf(workerSession),
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()

        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-details-queued-header"))
        rule.onNodeWithTag("assistant-details-queued-header").assertIsDisplayed()
        rule.onNodeWithText("Queued (1)", useUnmergedTree = true).assertIsDisplayed()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-progress-todo:todo-queued-after"))
        rule.onNodeWithTag("assistant-progress-todo:todo-queued-after").assertIsDisplayed()
        rule.onNodeWithText("Update Android drawer", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Waiting on Build API endpoint", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-parked")), useUnmergedTree = true)
            .assertCountEquals(1)
    }

    @Test
    fun `single-step tasks distinguish projected queue from Not started`() {
        val projectedQueuedTask = Todo(
            id = "todo-queued-plain",
            title = "Prepare release checklist",
            origin = "main",
            view = TodoSummary(section = TodoListSection.Waiting, reason = TodoReason.Queued),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val undispatchedTask = Todo(
            id = "todo-undispatched",
            title = "Draft release notes",
            origin = "main",
            createdAt = nowIso,
            updatedAt = nowIso,
        )

        val host = hostFor(todos = listOf(projectedQueuedTask, undispatchedTask), sessions = emptyList())
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()
        val undispatchedTag = "assistant-progress-todo:todo-undispatched"
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(undispatchedTag))
        rule.onAllNodes(hasText("Not started") and hasAnyAncestor(hasTestTag(undispatchedTag)), useUnmergedTree = true)
            .assertCountEquals(1)
        val queuedTag = "assistant-progress-todo:todo-queued-plain"
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag(queuedTag))
        rule.onAllNodes(hasText("Queued") and hasAnyAncestor(hasTestTag(queuedTag)), useUnmergedTree = true)
            .assertCountEquals(1)
    }

    @Test
    fun `running tray preserves background records and shelved without quiet schedules or inflated badge`() {
        val staleIso = Instant.now().minusSeconds(60 * 3600).toString()
        val activeSession = Session(
            machineId = "m1",
            sessionId = "s-active-bg",
            title = "Active runner",
            state = "working",
            status = "working",
            activity = "Checking build",
        )
        val activeTask = Todo(
            id = "todo-active-bg",
            title = "Build release artifact",
            origin = "main",
            agents = listOf(TodoAgent("m1", "s-active-bg")),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val queuedTask = Todo(
            id = "todo-queued-bg",
            title = "Deploy staging build",
            origin = "main",
            after = listOf("todo-active-bg"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val externalTask = Todo(
            id = "todo-external-bg",
            title = "Wait for upstream merge",
            origin = "main",
            supervision = Supervision(state = "parked"),
            prStatus = TodoPRStatus(url = "https://example.test/pr/43", state = "open", checks = "passing", review = "required"),
            createdAt = nowIso,
            updatedAt = nowIso,
        )
        val shelvedTask = Todo(
            id = "todo-shelved-bg",
            title = "Old archived spike",
            origin = "main",
            createdAt = staleIso,
            updatedAt = staleIso,
        )

        val host = hostFor(
            todos = listOf(activeTask, queuedTask, externalTask, shelvedTask),
            sessions = listOf(activeSession),
        )
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState()
        var backgroundClicks = 0

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 640.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                        backgroundRecords = true, onBackground = { backgroundClicks++ },
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onAllNodes(hasText("2") and hasAnyAncestor(hasTestTag("assistant-entry-running")), useUnmergedTree = true)
            .assertCountEquals(1)
        rule.onAllNodes(hasText("1") and hasAnyAncestor(hasTestTag("assistant-entry-parked")), useUnmergedTree = true)
            .assertCountEquals(1)

        rule.onNodeWithTag("assistant-entry-running").performClick()
        rule.waitForIdle()

        rule.onNodeWithText("2 items", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("Supervision and schedules", substring = true, useUnmergedTree = true).assertCountEquals(0)
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-tray-shelved"))
        rule.onNodeWithTag("assistant-tray-shelved").assertIsDisplayed()
        rule.onNode(hasScrollToNodeAction()).performScrollToNode(hasTestTag("assistant-tray-background"))
        rule.onNodeWithTag("assistant-tray-background").assertIsDisplayed()
        rule.onNodeWithText("Background records", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-background").performClick()
        rule.waitForIdle()
        assertEquals(1, backgroundClicks)
    }

    @Test
    fun `running tray empty state respects actionable background records entry without leaving a blank drawer`() {
        val host = hostFor(todos = emptyList(), sessions = emptyList())
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }
        val callbackState = mutableStateOf<(() -> Unit)?>(null)
        var backgroundClicks = 0
        callbackState.value = { backgroundClicks++ }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Brief) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                        backgroundRecords = true, onBackground = callbackState.value,
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("0 items", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-tray-background").assertIsDisplayed()
        rule.onAllNodesWithText("Supervision and schedules", substring = true, useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("assistant-tray-background").performClick()
        rule.waitForIdle()
        assertEquals(1, backgroundClicks)

        callbackState.value = null
        rule.waitForIdle()
        rule.onAllNodesWithTag("assistant-tray-background").assertCountEquals(0)
        rule.onNodeWithText("No tasks in progress", useUnmergedTree = true).assertIsDisplayed()
    }

    @Test
    fun `running tray hides empty state when only not-started personal tasks exist`() {
        val personalFirst = Todo(id = "t-personal-only-1", title = "Renew passport", createdAt = nowIso, updatedAt = nowIso)
        val personalSecond = Todo(id = "t-personal-only-2", title = "Book dentist", createdAt = nowIso, updatedAt = nowIso)
        val host = hostFor(todos = listOf(personalFirst, personalSecond), sessions = emptyList())
        val store = AppStyleStore(rule.activity)
        val trayState = AssistantTrayState().apply { expanded = AssistantTray.Running }

        rule.setContent {
            CompositionLocalProvider(LocalAppStyleStore provides store) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Brief) {
                    AssistantTrays(
                        host, trayState, emptyList(), emptyList(), { 540.dp },
                        busy = false, enabled = true, onApprove = {}, onReview = {}, onSend = {},
                        backgroundRecords = false, onBackground = null,
                    )
                }
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("0 items", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithTag("assistant-running-not-started-header").assertIsDisplayed()
        rule.onNodeWithText("Not started \u00b7 2", useUnmergedTree = true).assertIsDisplayed()
        rule.onAllNodesWithText("No tasks in progress", useUnmergedTree = true).assertCountEquals(0)
        rule.onNodeWithTag("assistant-running-not-started-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("assistant-not-started-t-personal-only-1").assertIsDisplayed()
        rule.onNodeWithTag("assistant-not-started-t-personal-only-2").assertIsDisplayed()
        rule.onAllNodesWithText("No tasks in progress", useUnmergedTree = true).assertCountEquals(0)
    }

    @Test
    fun `formatRowStepStatus formats external wait reasons, PR blockers, parked review notes, and strips internal IDs`() {
        fun makeStep(
            todo: Todo,
            state: RowStepState = RowStepState.Waiting,
            restStatus: TodoRestStatus? = null,
            waitingOnTitles: List<String> = emptyList(),
            passiveExternal: Boolean = false,
            externalWaitReason: String? = null,
        ) = RowSubtaskStep(
            todo = todo,
            title = todo.title,
            state = state,
            restStatus = restStatus,
            waitingOnTitles = waitingOnTitles,
            passiveExternal = passiveExternal,
            externalWaitReason = externalWaitReason,
        )

        val steps = listOf(
            makeStep(
                todo = Todo(
                    id = "s-ext",
                    title = "Wait on CI",
                    wait = TodoWait(kind = TodoWaitKind.ExternalEvent, reason = "CI approval pending session_id=ses_11223344\nLine 2"),
                ),
                passiveExternal = true,
                externalWaitReason = "CI approval pending",
            ),
            makeStep(
                todo = Todo(id = "s-pr", title = "Fix PR conflicts"),
                restStatus = TodoRestStatus.PrConflicts,
                passiveExternal = true,
            ),
            makeStep(
                todo = Todo(
                    id = "s-parked-note",
                    title = "Parked for reviewer",
                    supervision = Supervision(state = "parked", reviews = listOf(TaskReview(verdict = "parked", note = "Waiting on design review agy-12345678"))),
                ),
                passiveExternal = true,
            ),
            makeStep(
                todo = Todo(id = "s-queued", title = "Run follow-up"),
                state = RowStepState.Queued,
                waitingOnTitles = listOf("Build API"),
            ),
            makeStep(
                todo = Todo(id = "s-not-started", title = "Unstarted step"),
                state = RowStepState.NotStarted,
            ),
        )

        val actual = mutableListOf<String>()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                for (step in steps) {
                    actual += formatRowStepStatus(step)
                }
            }
        }
        rule.waitForIdle()

        assertEquals(
            listOf(
                "CI approval pending",
                "PR has merge conflicts",
                "Waiting on design review",
                "Queued \u00b7 Waiting on Build API",
                "Not started",
            ),
            actual,
        )
    }
}
