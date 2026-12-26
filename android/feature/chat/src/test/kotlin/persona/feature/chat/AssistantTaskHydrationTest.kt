package persona.feature.chat

import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoSummary
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

/** A task listed without its agents is read when its detail opens, and only then says what runs it. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi")
class AssistantTaskHydrationTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()

    private val row = Todo(
        "t1", title = "Ship the importer", itemType = "task",
        view = TodoSummary(phase = TodoPhase.Working, section = TodoListSection.Working),
    )
    private val reads = mutableListOf<String>()
    private var answer = CompletableDeferred<Todo>()
    private var narrow = true

    private val api = object : TasksApi {
        override suspend fun todos() = listOf(row)
        override suspend fun todo(id: String): Todo {
            reads += id
            return answer.await().also { narrow = false }
        }
        override fun todoNeedsDetail(todo: Todo) = narrow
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

    private fun open() {
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val tasks = TasksStore(api, connection, scope)
        val sessions = listOf(Session(machineId = "m1", sessionId = "s1", title = "Importer"))
        val host = AssistantTaskHost(tasks, "main", sessions, { "Test computer" }, {}, {}, {})
        rule.setContent { PersonaTheme(reduceMotion = true) { AssistantTaskPage(TaskSheet.Task("t1"), host, onDismiss = {}) } }
        settle()
    }

    private fun settle() {
        Snapshot.sendApplyNotifications()
        rule.waitForIdle()
    }

    @Test fun openingReadsTheDetailAndThenOffersTheAgentsChat() {
        open()

        assertEquals(listOf("t1"), reads)
        rule.onNodeWithText("Loading").assertIsDisplayed()
        rule.onNodeWithText("Starting the agent").assertDoesNotExist()

        answer.complete(row.copy(agents = listOf(TodoAgent("m1", "s1"))))
        settle()

        rule.onNodeWithText("Open chat").assertIsDisplayed()
        assertEquals(listOf("t1"), reads)
    }

    @Test fun aFailedReadOffersRetryInsteadOfSayingTheAgentIsStarting() {
        open()
        answer.completeExceptionally(IOException("offline"))
        settle()

        rule.onNodeWithText("Starting the agent").assertDoesNotExist()
        answer = CompletableDeferred(row.copy(agents = listOf(TodoAgent("m1", "s1"))))
        rule.onNodeWithText("Retry").performClick()
        settle()

        rule.onNodeWithText("Open chat").assertIsDisplayed()
        assertEquals(listOf("t1", "t1"), reads)
    }
}
