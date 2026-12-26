package persona.feature.chat

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

/** A started plan says how many of its Agents really started, and why the others did not, in the app's language. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi")
class PlanCardOutcomeTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()

    private val api = object : TasksApi {
        override suspend fun todos() = emptyList<Todo>()
        override suspend fun feed(conversation: String, since: String?) = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("not used")
        override suspend fun dismissPlan(id: String): TaskPlan = error("not used")
        override suspend fun retryTask(todoId: String): Todo = error("not used")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("not used")
        override suspend fun today(conversation: String): FeedItem = error("not used")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private fun show(vararg tasks: PlanTask) {
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val host = AssistantTaskHost(TasksStore(api, connection, scope), "main", emptyList(), { "Test computer" }, {}, {}, {})
        rule.setContent { PersonaTheme(reduceMotion = true) { PlanCard(TaskPlan("p1", "main", tasks.toList(), "started"), host) } }
    }

    private val ok = PlanTask("Write the notes")
    private val changed = PlanTask("Fix the build",
        error = "The execution permission or workspace has changed. Review the task before confirming again.")

    @Test fun everyTaskStartedKeepsTheCheck() {
        show(ok, ok.copy(title = "Look into the crash"))

        rule.onNodeWithTag("plan-started").assertTextEquals("✓ Started 2 tasks")
    }

    @Test fun someStartedSaysHowManyWithoutTheCheck() {
        show(ok, changed)

        rule.onNodeWithTag("plan-started-partial").assertIsDisplayed()
        rule.onNodeWithText("Started 1 of 2 tasks").assertIsDisplayed()
        rule.onNodeWithTag("plan-started").assertDoesNotExist()
    }

    @Test fun noneStartedNeverSaysStarted() {
        show(changed)

        rule.onNodeWithTag("plan-started-none").assertIsDisplayed()
        rule.onNodeWithText("Didn't start · 1 task").assertIsDisplayed()
        rule.onNodeWithText("✓ Started 1 task").assertDoesNotExist()
    }

    @Test fun aCodedFailureIsSaidByItsCode() {
        show(changed.copy(error = "fatal: already exists", errorCode = "worktree_path_taken"))

        rule.onNodeWithText("“Fix the build” didn't start: A workspace from an earlier try is still in the way").assertIsDisplayed()
    }

    @Test fun anUnknownAndABlankReasonStillSaySomething() {
        show(changed.copy(error = "exit status 1"), changed.copy(title = "Tidy up", error = " "))

        rule.onNodeWithText("“Fix the build” didn't start: exit status 1").assertIsDisplayed()
        rule.onNodeWithText("“Tidy up” didn't start: unknown reason").assertIsDisplayed()
    }

    @Test @Config(qualifiers = "zh-rCN-w400dp-h1400dp-xhdpi")
    fun theHubsEnglishRefusalIsSaidInChinese() {
        show(changed)

        rule.onNodeWithText("1 个任务没开起来").assertIsDisplayed()
        rule.onNodeWithText("「Fix the build」没开起来：本次执行权限或工作区已变化，请重新核对后再确认。").assertIsDisplayed()
    }

    @Test @Config(qualifiers = "ja-w400dp-h1400dp-xhdpi")
    fun theHubsEnglishRefusalIsSaidInJapanese() {
        show(changed)

        rule.onNodeWithText("「Fix the build」を開始できませんでした：実行権限または作業場所が変わりました。内容を確認してからもう一度承認してください。").assertIsDisplayed()
    }
}
