package persona.core.domain.tasks

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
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
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoAskAnswer
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoAskOutcome

@OptIn(ExperimentalCoroutinesApi::class)
class TasksStorePermissionConfirmTest {
    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class CodedError(
        override val message: String,
        override val status: Int?,
        override val code: String?,
    ) : Exception(message), HubCodedFailure

    @Test fun executionPermissionChangedIsNotTreatedAsStaleAndReloadsTodos() = runTest {
        val conflict = CodedError("Permissions changed", status = 409, code = CODE_EXECUTION_PERMISSION_CHANGED)
        assertTrue(isExecutionPermissionChanged(conflict))
        assertFalse(isStaleAskConflict(conflict))

        val previewConflict = CodedError("Preview changed", status = 409, code = CODE_PERMISSION_PREVIEW_CHANGED)
        assertTrue(isPermissionPreviewChanged(previewConflict))

        var reloads = 0
        val todo = Todo(
            id = "t-1",
            title = "Fix auth",
            ask = TodoAsk(outcome = "decide", askedAt = "2026-12-19T10:00:00Z", question = "Switch to writable?"),
        )
        val capturedAskAnswers = mutableListOf<TodoAskAnswer>()
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf("todo_asks", TASK_PLAN_PERMISSION_PREVIEW_FEATURE))
            override suspend fun todos(): List<Todo> = listOf(todo).also { reloads++ }
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
            override suspend fun answerAsk(todoId: String, askId: String, answer: TodoAskAnswer, operationId: String?): TodoAskAnswered {
                capturedAskAnswers += answer
                throw conflict
            }
            override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?): PlanPermissionReview =
                PlanPermissionReview(readyCount = 1, permissions = listOf(TaskPermissionPreview(effective = "auto", revision = "r1")))
            override suspend fun startPlanWithPermissions(
                id: String,
                remember: Boolean,
                tasks: List<PlanTask>?,
                permissions: List<TaskPermissionPreview>,
                startReadyOnly: Boolean,
            ): TaskPlan = TaskPlan(id = id, state = "started", tasks = listOf(PlanTask(title = "T1", permissionDeferred = true)))
        }
        val store = TasksStore(api, connection, backgroundScope)
        store.reloadTodos()
        runCurrent()
        val before = reloads
        var reportedError: Throwable? = null
        var doneCalled = false
        store.answerTask(
            todo = todo,
            answer = AskAnswer.Option("Start fixes", executionMode = "default", executionRevision = "rev-1"),
            onError = { reportedError = it },
            onChanged = {},
            onDone = { doneCalled = true },
        )
        runCurrent()
        assertFalse(doneCalled)
        assertTrue("Expected execution_permission_changed, got $reportedError", reportedError != null && isExecutionPermissionChanged(reportedError!!))
        assertEquals("default", capturedAskAnswers.single().executionMode)
        assertEquals("rev-1", capturedAskAnswers.single().executionRevision)
        assertTrue(reloads > before)
    }

    @Test fun deferredPlanStartRoutesToPermissionStartEndpoint() = runTest {
        var usedPermissionStart = false
        var sentReadyOnly = false
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))
            override suspend fun todos(): List<Todo> = emptyList()
            override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("should not call legacy start")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
            override suspend fun startPlanWithPermissions(
                id: String,
                remember: Boolean,
                tasks: List<PlanTask>?,
                permissions: List<TaskPermissionPreview>,
                startReadyOnly: Boolean,
            ): TaskPlan {
                usedPermissionStart = true
                sentReadyOnly = startReadyOnly
                return TaskPlan(id = id, state = "started", tasks = listOf(PlanTask(title = "T1", todoId = "t-1"), PlanTask(title = "T2", permissionDeferred = true)))
            }
        }
        val store = TasksStore(api, connection, backgroundScope)
        val plan = TaskPlan(id = "p-1", state = "open", tasks = listOf(PlanTask(title = "T1"), PlanTask(title = "T2")))
        store.startPlanWithPermissions(
            plan = plan,
            remember = false,
            onError = { throw it },
            permissions = listOf(TaskPermissionPreview(effective = "auto", revision = "r1")),
            startReadyOnly = true,
        )
        runCurrent()
        assertTrue(usedPermissionStart)
        assertTrue(sentReadyOnly)
        assertTrue(store.plans.value["p-1"]?.hasDeferredTasks == true)
    }
}
