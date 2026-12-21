package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.TASK_PLAN_PERMISSION_PREVIEW_FEATURE
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.TasksStore

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class ExecutionPermissionUiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After fun close() {
        scope.cancel()
    }

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    @Test fun decisionWithExecutionOfferAdjustsOnceAndSubmitsRevision() {
        val sent = mutableListOf<AskAnswer>()
        val askedAt = Instant.now().minusSeconds(120).toString()
        val todo = Todo(
            id = "todo-exec",
            title = "Fix auth token refresh",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = askedAt,
                question = "Review found 2 issues. Switch to a writable workspace to fix?",
                options = listOf(
                    TodoDecisionOption(
                        label = "Start fixes",
                        leadsTo = "Use isolated workspace",
                        executionPermission = TodoExecutionPermission(
                            revision = "rev-exec-1",
                            roleHandle = "builder",
                            roleLabel = "Builder",
                            machine = "mac-studio",
                            host = "herdr",
                            agent = "Claude Code",
                            workspace = "/Users/me/app-fix",
                            mode = "auto",
                            source = "agent",
                            allowedModes = listOf("default", "auto", "bypassPermissions"),
                        ),
                    ),
                    TodoDecisionOption(label = "Stop"),
                ),
            ),
        )
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))
            override suspend fun todos(): List<Todo> = listOf(todo)
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
            override suspend fun answerTask(todoId: String, askedAt: String, answer: AskAnswer) {
                sent += answer
            }
        }
        val store = TasksStore(api, connection, scope)
        store.reloadTodos()
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "conv-1",
            sessions = emptyList(),
            machineName = { if (it == "mac-studio") "Mac Studio" else it },
            onOpen = {},
            onError = { throw it },
            say = {},
        )
        val dark = mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true) {
                Box(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l).testTag("exec-shot")) {
                    TaskDecisionAnswers(todo, todo.ask!!, host, onOpen = {})
                }
            }
        }
        rule.onNodeWithTag("decision-exec-perm-0-mode", useUnmergedTree = true).assertIsDisplayed()
        capture("exec-shot", "android-decision-execution-permission-light")
        rule.runOnIdle { dark.value = true }
        capture("exec-shot", "android-decision-execution-permission-dark")

        rule.runOnIdle { dark.value = false }
        rule.onNodeWithTag("decision-exec-perm-0-adjust", useUnmergedTree = true).performClick()
        rule.onNodeWithTag("decision-exec-perm-0-option-default", useUnmergedTree = true).performClick()
        rule.onNodeWithTag("decision-leads-0").performClick()
        rule.waitForIdle()
        val chosen = sent.single() as AskAnswer.Option
        assertEquals("Start fixes", chosen.label)
        assertEquals("default", chosen.executionMode)
        assertEquals("rev-exec-1", chosen.executionRevision)
    }

    @Test fun planPermissionPreviewShowsMixedPartialStartAndCapturesShots() {
        var startedReadyOnly = false
        val plan = TaskPlan(
            id = "plan-perm-1",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(
                PlanTask(title = "Update API handler", machine = "mac-studio", cwd = "/Users/me/server"),
                PlanTask(title = "Audit billing logs", machine = "mac-studio", cwd = "/Users/me/billing", readonly = true),
            ),
        )
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))
            override suspend fun todos(): List<Todo> = emptyList()
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("legacy start unused")
            override suspend fun dismissPlan(id: String): TaskPlan = plan.copy(state = "dismissed")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
            override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?): PlanPermissionReview =
                PlanPermissionReview(
                    readyCount = 1,
                    blockedCount = 1,
                    permissions = listOf(
                        TaskPermissionPreview(
                            effective = "auto",
                            source = "agent",
                            revision = "rev-1",
                            allowedModes = listOf("default", "auto"),
                            machine = "mac-studio",
                            role = "Builder",
                            workspace = "/Users/me/server",
                            host = "herdr",
                            agent = "Claude Code",
                        ),
                        TaskPermissionPreview(
                            effective = "plan",
                            source = "role",
                            reason = "readonly",
                            revision = "",
                            allowedModes = listOf("plan"),
                            machine = "mac-studio",
                            role = "Reviewer",
                            workspace = "/Users/me/billing",
                            host = "herdr",
                            agent = "Claude Code",
                        ),
                    ),
                )
            override suspend fun startPlanWithPermissions(
                id: String,
                remember: Boolean,
                tasks: List<PlanTask>?,
                permissions: List<TaskPermissionPreview>,
                startReadyOnly: Boolean,
            ): TaskPlan {
                startedReadyOnly = startReadyOnly
                return plan.copy(state = "started", tasks = listOf(plan.tasks[0].copy(todoId = "t-1"), plan.tasks[1].copy(permissionDeferred = true)))
            }
        }
        val store = TasksStore(api, connection, scope)
        store.reloadTodos()
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "conv-1",
            sessions = emptyList(),
            machineName = { if (it == "mac-studio") "Mac Studio" else it },
            onOpen = {},
            onError = { throw it },
            say = {},
        )
        val dark = mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, style = AppStyle.Glass, reduceMotion = true) {
                Box(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l).testTag("plan-shot")) {
                    PlanCard(plan, host)
                }
            }
        }
        rule.onNodeWithText("Start 1 ready").assertIsDisplayed()
        capture("plan-shot", "android-plan-permission-preview-light")
        rule.runOnIdle { dark.value = true }
        capture("plan-shot", "android-plan-permission-preview-dark")

        rule.onNodeWithTag("plan-start-plan-perm-1").performClick()
        assertTrue(startedReadyOnly)
    }

    @Test fun planPermissionModeOverrideRepreviewsAndSubmitsFreshSnapshot() {
        val previewCalls = mutableListOf<List<PlanTask>?>()
        var submittedEdits: List<PlanTask>? = null
        var submittedPermissions: List<TaskPermissionPreview> = emptyList()
        val plan = TaskPlan(
            id = "plan-override-1",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(
                PlanTask(title = "Update config", machine = "mac-studio", cwd = "/Users/me/server", permission = "auto"),
            ),
        )
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))
            override suspend fun todos(): List<Todo> = emptyList()
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("legacy start unused")
            override suspend fun dismissPlan(id: String): TaskPlan = plan.copy(state = "dismissed")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
            override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?): PlanPermissionReview {
                previewCalls += tasks
                val requested = tasks?.firstOrNull()?.permission ?: "auto"
                return PlanPermissionReview(
                    readyCount = 1,
                    blockedCount = 0,
                    permissions = listOf(
                        TaskPermissionPreview(
                            requested = requested,
                            effective = requested,
                            source = if (requested == "default") "explicit" else "agent",
                            revision = if (requested == "default") "rev-fresh-2" else "rev-initial-1",
                            allowedModes = listOf("default", "auto"),
                            machine = "mac-studio",
                            role = "Builder",
                            workspace = "/Users/me/server",
                            host = "herdr",
                            agent = "Claude Code",
                        ),
                    ),
                )
            }
            override suspend fun startPlanWithPermissions(
                id: String,
                remember: Boolean,
                tasks: List<PlanTask>?,
                permissions: List<TaskPermissionPreview>,
                startReadyOnly: Boolean,
            ): TaskPlan {
                submittedEdits = tasks
                submittedPermissions = permissions
                return plan.copy(state = "started", tasks = listOf(plan.tasks[0].copy(todoId = "t-1")))
            }
        }
        val store = TasksStore(api, connection, scope)
        store.reloadTodos()
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "conv-1",
            sessions = emptyList(),
            machineName = { if (it == "mac-studio") "Mac Studio" else it },
            onOpen = {},
            onError = { throw it },
            say = {},
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, style = AppStyle.Glass, reduceMotion = true) {
                PlanCard(plan, host)
            }
        }
        rule.waitForIdle()
        assertEquals(1, previewCalls.size)

        rule.onNodeWithTag("plan-task-perm-0-adjust", useUnmergedTree = true).performClick()
        rule.onNodeWithTag("plan-task-perm-0-option-default", useUnmergedTree = true).performClick()
        rule.waitForIdle()

        assertEquals(2, previewCalls.size)
        assertEquals("default", previewCalls[1]?.single()?.permission)

        rule.onNodeWithTag("plan-start-plan-override-1").performClick()
        rule.waitForIdle()

        assertEquals("default", submittedEdits?.single()?.permission)
        assertEquals("default", submittedPermissions.single().requested)
        assertEquals("default", submittedPermissions.single().effective)
        assertEquals("explicit", submittedPermissions.single().source)
        assertEquals("rev-fresh-2", submittedPermissions.single().revision)
    }

    private fun capture(tag: String, filename: String) {
        val directory = File(System.getProperty("persona.shots") ?: "build/permission-ux-shots").also { it.mkdirs() }
        val image = rule.onNodeWithTag(tag).captureToImage().asAndroidBitmap()
        File(directory, "$filename.png").outputStream().use { assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }
}
