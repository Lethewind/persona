package persona.core.hub

import java.util.Collections
import java.util.concurrent.ConcurrentHashMap
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.domain.tasks.TaskState

/** The list names no Agents; a task's detail does, and must be read once and then stay. */
class TaskDetailHydrationHttpTest {
    private class Task(var updatedAt: String = "2026-12-26T01:00:00Z", var agent: String? = "s1", var failDetail: Boolean = false)

    private val tasks = ConcurrentHashMap<String, Task>()
    private val requests = Collections.synchronizedList(mutableListOf<String>())
    private var revision: String? = null
    private val server = MockWebServer()

    @Before fun start() {
        AssistantManagerChoice.reset()
        AssistantManagerChoice.forgetItems()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse = respond(request)
        }
    }

    @After fun stop() {
        server.shutdown()
        AssistantManagerChoice.reset()
        AssistantManagerChoice.forgetItems()
    }

    private fun row(id: String, task: Task, detail: Boolean): String {
        val agents = task.agent?.takeIf { detail }?.let { ",\"agents\":[{\"machine_id\":\"m1\",\"session_id\":\"$it\"}]" }.orEmpty()
        return """{"id":"$id","title":"$id","phase":"working","updated_at":"${task.updatedAt}"$agents}"""
    }

    private fun respond(request: RecordedRequest): MockResponse {
        val path = request.path.orEmpty().substringBefore('?')
        requests += path
        val ok = MockResponse().setHeader(TASKS_OWNER_ROWS_HEADER, "1")
        return when {
            path == "/api/v1/tasks/revision" -> MockResponse().setResponseCode(304)
            path == "/api/v1/tasks" -> {
                revision?.let { ok.setHeader(TASKS_REVISION_HEADER, it) }
                val closed = request.requestUrl?.queryParameter("filter") == "closed"
                val rows = if (closed) "" else tasks.entries.sortedBy { it.key }.joinToString(",") { row(it.key, it.value, false) }
                ok.setBody("""{"tasks":[$rows]}""")
            }
            path.startsWith("/api/v1/tasks/") -> {
                val id = path.substringAfterLast('/')
                val task = tasks.getValue(id)
                if (task.failDetail) MockResponse().setResponseCode(500) else ok.setBody("""{"task":${row(id, task, true)}}""")
            }
            path == "/api/v1/modules/personal-todos/items" -> ok.setBody("""{"items":[]}""")
            else -> MockResponse().setResponseCode(404)
        }
    }

    private fun api(): HttpTasksApi {
        val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
        return HttpTasksApi({ path, method, body, options ->
            val requestBody = body?.toString()?.toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(server.url(path)).method(method, requestBody).apply {
                options.headers.forEach { (key, value) -> header(key, value) }
            }.build()
            http.newCall(request).execute()
        }, MutableStateFlow(emptySet()))
    }

    private fun detailReads() = requests.count { it.startsWith("/api/v1/tasks/") && it != "/api/v1/tasks/revision" }

    private suspend fun HttpTasksApi.row(id: String = "t1"): Todo = todoList().todos.single { it.id == id }

    private fun Todo.sessions() = agents.map { it.sessionId }

    @Test fun aFirstListReadsNoDetailsAndShowsAWorkingTaskAsWorking() = runBlocking {
        repeat(15) { tasks["t$it"] = Task() }
        val api = api()

        val rows = api.todoList().todos

        assertEquals(0, detailReads())
        assertTrue(rows.all { api.todoNeedsDetail(it) && it.agents.isEmpty() })
        assertEquals(TaskState.Working, TaskState.of(rows.first(), emptyList()))
    }

    @Test fun openingReadsThatOneDetailAndAnUnchangedListKeepsIt() = runBlocking {
        tasks["t1"] = Task()
        tasks["t2"] = Task()
        revision = "\"r1\""
        val api = api()
        api.todoList()

        val opened = requireNotNull(api.todo("t1"))

        assertEquals(listOf("s1"), opened.sessions())
        assertFalse(api.todoNeedsDetail(opened))
        assertEquals(1, detailReads())
        // The revision still matches, so this answer comes from the cache.
        assertEquals(listOf("s1"), api.row().sessions())
        assertTrue(requests.contains("/api/v1/tasks/revision"))
        assertEquals(1, detailReads())
        assertTrue(api.todoNeedsDetail(api.row("t2")))
    }

    @Test fun aReadTaskIsReadAgainWhenItsRowChangesEvenWithNothingRichOnIt() = runBlocking {
        tasks["t1"] = Task(agent = null)
        val api = api()
        api.todoList()
        api.todo("t1")

        tasks.getValue("t1").apply { updatedAt = "2026-12-26T02:00:00Z"; agent = "s2" }
        val changed = api.row()

        assertEquals(listOf("s2"), changed.sessions())
        assertFalse(api.todoNeedsDetail(changed))
        assertEquals(2, detailReads())
    }

    @Test fun aNeverReadWorkingRowThatChangesIsReadWithinTheListBudget() = runBlocking {
        repeat(15) { tasks["t${it + 10}"] = Task() }
        val api = api()
        api.todoList()

        tasks.values.forEach { it.updatedAt = "2026-12-26T02:00:00Z" }
        val rows = api.todoList().todos

        assertEquals(10, detailReads())
        assertEquals(10, rows.count { it.sessions() == listOf("s1") })
        assertEquals(5, rows.count { api.todoNeedsDetail(it) })
    }

    @Test fun aFailedDetailReadLeavesTheRowToBeReadAgain() = runBlocking {
        tasks["t1"] = Task(failDetail = true)
        val api = api()
        val listed = api.row()

        assertTrue(runCatching { api.todo("t1") }.isFailure)
        assertTrue(api.todoNeedsDetail(listed))

        tasks.getValue("t1").failDetail = false
        assertEquals(listOf("s1"), api.todo("t1")?.sessions())
    }

    @Test fun aRowFromTheDiskCacheIsReadAndAPersonalItemIsNot() {
        val api = api()

        assertTrue(api.todoNeedsDetail(Todo("t1", itemType = "task")))
        assertFalse(api.todoNeedsDetail(Todo("p1", itemType = "personal")))
    }
}
