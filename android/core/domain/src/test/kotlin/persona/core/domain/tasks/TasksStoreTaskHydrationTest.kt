package persona.core.domain.tasks

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoSummary

@OptIn(ExperimentalCoroutinesApi::class)
class TasksStoreTaskHydrationTest {
    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Api : TasksApi {
        var rows = emptyList<Todo>()
        var detail: Todo? = null
        val detailReads = mutableListOf<String>()
        val narrow = mutableSetOf<String>()
        var whileReading: suspend () -> Unit = {}

        override suspend fun todos() = rows
        override suspend fun todoList() = TodoListSnapshot(rows)
        override suspend fun todo(id: String): Todo? {
            detailReads += id
            whileReading()
            return detail?.also { narrow -= id }
        }
        override fun todoNeedsDetail(todo: Todo) = todo.id in narrow
        override suspend fun setTodoSeen(id: String, seen: Boolean) =
            rows.single { it.id == id }.copy(seenAt = SEEN)
        override suspend fun feed(conversation: String, since: String?) = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private val row = Todo(
        "t1", title = "Narrow", itemType = "task", after = listOf("t0"),
        view = TodoSummary(phase = TodoPhase.Working, section = TodoListSection.Working),
    )
    private val full = row.copy(after = emptyList(), agents = listOf(TodoAgent("m1", "s1")))

    private fun api() = Api().apply { rows = listOf(row); narrow += "t1"; detail = full }

    @Test fun aListedSummaryIsReadOnceAndReplacedInBothLists() = runTest {
        val api = api()
        val store = TasksStore(api, Connection(), backgroundScope)
        store.reloadTodos()
        runCurrent()

        val read = store.readTodo("t1")
        store.readTodo("t1")

        assertEquals(full.copy(after = listOf("t0")), read)
        assertEquals(listOf("t1"), api.detailReads)
        assertEquals(listOf(read), store.todos.value)
        assertEquals(listOf(read), store.todoWindow.value)
    }

    @Test fun aDetailThatCannotBeFoundKeepsTheListedRow() = runTest {
        val api = api().apply { detail = null }
        val store = TasksStore(api, Connection(), backgroundScope)
        store.reloadTodos()
        runCurrent()

        assertEquals(row, store.readTodo("t1"))
        assertEquals(listOf(row), store.todos.value)
    }

    @Test fun aWriteMadeWhileTheDetailIsOnItsWayIsKept() = runTest {
        val api = api()
        val store = TasksStore(api, Connection(), backgroundScope)
        store.reloadTodos()
        runCurrent()
        api.whileReading = { store.setTodoSeen("t1", true) }

        val read = requireNotNull(store.readTodo("t1"))

        assertEquals(SEEN, read.seenAt)
        assertEquals(full.agents, read.agents)
    }

    @Test fun aWorkingTaskWithNoListedAgentsIsNotCalledStarting() {
        assertEquals(TaskState.Working, TaskState.of(row, emptyList()))
        assertEquals(TaskState.NotStarted, TaskState.of(row.copy(view = null), emptyList()))
        assertEquals(TaskState.NotStarted, TaskState.of(row.copy(view = TodoSummary(phase = TodoPhase.Todo)), emptyList()))
        assertEquals(TaskState.Followup, TaskState.of(full, listOf(AgentState.Idle)))
    }

    private companion object {
        const val SEEN = "2026-12-26T03:00:00Z"
    }
}
