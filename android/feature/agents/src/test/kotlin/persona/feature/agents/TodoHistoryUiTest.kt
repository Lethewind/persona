package persona.feature.agents

import android.content.Context
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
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
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoHistoryPage
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.generated.TodoCounts
import persona.core.contracts.generated.TodoCountsSections
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w600dp-h1800dp-xhdpi")
class TodoHistoryUiTest {
    @get:Rule val rule = createComposeRule()

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    private val now = Instant.parse("2026-11-10T12:00:00Z")
    private val recent = Todo("recent", "Recent completed item", doneAt = "2026-11-09T12:00:00Z", doneBy = "user")
    private val old = Todo("old", "Older completed item", doneAt = "2026-11-08T12:00:00Z", doneBy = "user")
    private val oldest = Todo("oldest", "Earliest completed item", doneAt = "2026-11-07T12:00:00Z", doneBy = "user")
    private val direct = TodoHistoryCursor(null, "closed-first")
    private val second = TodoHistoryCursor(null, "closed-second")
    private val otherManager = TodoHistoryCursor("other", "other-first")

    @Before fun clearPrefs() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        for (name in listOf("todos_calendar", "todos_list")) {
            val _ = context.getSharedPreferences(name, Context.MODE_PRIVATE).edit().clear().commit()
        }
    }

    @After fun cancel() = scope.cancel()

    private fun mount(api: HistoryApi, assistant: CurrentAssistant? = CurrentAssistant()) {
        val store = TasksStore(api, StubConnection(), scope).also { it.reloadTodos() }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val todos by store.todos.collectAsState()
                TodosScreen(
                    todos = todos,
                    sessions = emptyList(),
                    tasks = store,
                    onBack = {},
                    onOpenTodo = {},
                    now = now,
                    assistant = assistant,
                )
            }
        }
    }

    @Test fun foldedHistoryLoadsOnlyTheShownAssistantsPagesAndDedupes() {
        val waiting = CompletableDeferred<TodoHistoryPage>()
        val api = HistoryApi(TodoListSnapshot(listOf(recent), closedCursors = listOf(direct, otherManager))) {
            when (it) {
                direct -> waiting.await()
                second -> TodoHistoryPage(listOf(old, oldest))
                else -> error("history from the other assistant")
            }
        }
        mount(api)
        rule.onNodeWithText(recent.title).assertDoesNotExist()
        rule.onNodeWithTag("todo-history-Done").assertDoesNotExist()
        assertEquals(emptyList<TodoHistoryCursor>(), api.historyReads)

        rule.onNodeWithTag("todos-legacy-section-Done").performClick()
        rule.onNodeWithText(recent.title).assertIsDisplayed()
        rule.onNodeWithTag("todo-history-Done").assertIsNotEnabled()
        rule.onNodeWithText("Loading older to-dos…").assertIsDisplayed()
        assertEquals(listOf(direct), api.historyReads)

        rule.runOnIdle { val _ = waiting.complete(TodoHistoryPage(listOf(recent, old), second.cursor)) }
        rule.onAllNodesWithText(recent.title).assertCountEquals(1)
        rule.onNodeWithText(old.title).assertIsDisplayed()

        rule.onNodeWithTag("todo-history-Done").performClick()
        rule.onNodeWithText(oldest.title).assertIsDisplayed()
        rule.onAllNodesWithText(old.title).assertCountEquals(1)
        rule.onNodeWithTag("todo-history-Done").assertDoesNotExist()
        assertEquals(listOf(direct, second), api.historyReads)
    }

    @Test fun failedClosedPageKeepsVisibleHistoryAndRetriesTheSameCursor() {
        var tries = 0
        val api = HistoryApi(TodoListSnapshot(listOf(recent), closedCursors = listOf(direct))) {
            if (tries++ == 0) error("temporarily unavailable")
            TodoHistoryPage(listOf(old))
        }
        mount(api)

        rule.onNodeWithTag("todos-legacy-section-Done").performClick()
        rule.onNodeWithText(recent.title).assertIsDisplayed()
        rule.onNodeWithText("Couldn't load older to-dos.").assertIsDisplayed()
        rule.onNodeWithText("Retry").performClick()
        rule.onNodeWithText(old.title).assertIsDisplayed()
        rule.onNodeWithTag("todo-history-Done").assertDoesNotExist()
        assertEquals(listOf(direct, direct), api.historyReads)
    }

    @Test fun legacyCompleteListHasNoHistoryRequest() {
        val api = HistoryApi(TodoListSnapshot(listOf(recent, old)))
        mount(api)

        rule.onNodeWithTag("todos-legacy-section-Done").performClick()
        rule.onNodeWithText(recent.title).assertIsDisplayed()
        rule.onNodeWithText(old.title).assertIsDisplayed()
        rule.onNodeWithTag("todo-history-Done").assertDoesNotExist()
        assertEquals(emptyList<TodoHistoryCursor>(), api.historyReads)
    }

    @Test fun authoritativeDoneCountIncludesRowsBeyondTheWindow() {
        val completed = TodoSummary(TodoPhase.Done, TodoListSection.Done, TodoReason.Completed)
        val snapshot = TodoListSnapshot(
            todos = listOf(recent.copy(view = completed)),
            counts = TodoCounts(sections = TodoCountsSections(done = 73)),
            closedCursors = listOf(direct),
        )
        val api = HistoryApi(snapshot) {
            TodoHistoryPage(listOf(old.copy(view = completed)))
        }
        mount(api, assistant = null)

        rule.onNodeWithText("73").assertIsDisplayed()
        rule.onNodeWithTag("todos-section-done").performClick()
        rule.onNodeWithText(old.title).assertIsDisplayed()
        rule.onNodeWithText("73").assertIsDisplayed()
        assertEquals(listOf(direct), api.historyReads)
    }

    @Test fun legacyCancelledSectionCanOpenBeforeAnyCancelledRowsAreLoaded() {
        val cancelled = old.copy(title = "Older cancelled item", cancelledAt = old.doneAt)
        val api = HistoryApi(TodoListSnapshot(listOf(recent), closedCursors = listOf(direct))) {
            TodoHistoryPage(listOf(cancelled))
        }
        mount(api)

        rule.onNodeWithTag("todos-legacy-section-Cancelled").performClick()
        rule.onNodeWithText(cancelled.title).assertIsDisplayed()
        assertEquals(listOf(direct), api.historyReads)
    }

    private class HistoryApi(
        private val snapshot: TodoListSnapshot,
        private val page: suspend (TodoHistoryCursor) -> TodoHistoryPage = { error("unexpected history read") },
    ) : TasksApi {
        val historyReads = mutableListOf<TodoHistoryCursor>()

        override suspend fun todos() = snapshot.todos
        override suspend fun todoList() = snapshot
        override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage {
            historyReads += cursor
            return page(cursor)
        }
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class StubConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }
}
