package persona.spacepro

import java.io.File
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneOffset
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchResponse
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.TodoDue
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.TaskWatchUnsupportedException
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoHistoryPage
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.generated.TodoWaitWatch
import persona.core.contracts.generated.TodoWaitWatchRisk
import persona.core.contracts.generated.TodoWaitWatchTrigger
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.SpatialParityCoordinator
import persona.spacepro.state.SpatialTodoNoticeKind
import persona.spacepro.state.SpatialTodosCoordinator
import persona.spacepro.state.SpatialTodosModel
import persona.spacepro.state.SpatialTodosWorkbenchState
import persona.spacepro.state.SpatialUiState

class SpaceProWave35DeepTodosTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeTasksApi(
        var onPatchTodo: suspend (String, String?, String?, Boolean?) -> Todo = { id, t, n, _ ->
            Todo(id = id, title = t.orEmpty(), notes = n.orEmpty())
        },
        var onSetPriority: suspend (String, String) -> Todo = { id, p ->
            Todo(id = id, title = id, priority = p.ifEmpty { null })
        },
        var onSetDue: suspend (String, TodoDue) -> Todo = { id, due ->
            Todo(id = id, title = id).withDue(due)
        },
        var onClearDue: suspend (String) -> Todo = { id ->
            Todo(id = id, title = id).withoutDue()
        },
        var onSetSeen: suspend (String, Boolean) -> Todo = { id, seen ->
            Todo(id = id, title = id, doneAt = "2026-12-20T09:00:00Z", seenAt = if (seen) "2026-12-20T10:00:00Z" else null)
        },
        var onDelete: suspend (String) -> Unit = {},
        var onHistory: suspend (TodoHistoryCursor) -> TodoHistoryPage = { TodoHistoryPage(emptyList()) },
        var onDecisions: suspend (String) -> List<TodoDecision> = { emptyList() },
        var onAddDecision: suspend (String, String, String, String, String) -> TodoDecision = { id, q, c, r, s ->
            TodoDecision(id = "dec-new", todoId = id, question = q, choice = c, reason = r, supersedesId = s, source = "manual")
        },
        var onBatch: suspend (List<TodoDecisionBatchItem>) -> TodoDecisionBatchResponse = { items ->
            TodoDecisionBatchResponse(
                results = items.map { TodoDecisionBatchResult(todoId = it.todoId, ok = true, status = 200) },
                succeeded = items.size,
                failed = 0,
            )
        },
        var onCheckWatch: suspend (String, String) -> Unit = { _, _ -> },
        var onStopWatch: suspend (String, String) -> Unit = { _, _ -> },
    ) : TasksApi {
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo =
            onPatchTodo(id, title, notes, done)
        override suspend fun setTodoPriority(id: String, priority: String): Todo = onSetPriority(id, priority)
        override suspend fun setTodoDue(id: String, due: TodoDue): Todo = onSetDue(id, due)
        override suspend fun clearTodoDue(id: String): Todo = onClearDue(id)
        override suspend fun setTodoSeen(id: String, seen: Boolean): Todo = onSetSeen(id, seen)
        override suspend fun deleteTodo(id: String) = onDelete(id)
        override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage = onHistory(cursor)
        override suspend fun todoDecisions(todoId: String): List<TodoDecision> = onDecisions(todoId)
        override suspend fun addTodoDecision(
            todoId: String,
            question: String,
            choice: String,
            reason: String,
            supersedesId: String,
        ): TodoDecision = onAddDecision(todoId, question, choice, reason, supersedesId)
        override suspend fun submitTodoDecisionsBatch(items: List<TodoDecisionBatchItem>): TodoDecisionBatchResponse =
            onBatch(items)
        override suspend fun checkTaskWatch(todoId: String, parkAt: String) = onCheckWatch(todoId, parkAt)
        override suspend fun stopTaskWatch(todoId: String, parkAt: String) = onStopWatch(todoId, parkAt)
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = TaskPlan(id = id)
        override suspend fun dismissPlan(id: String): TaskPlan = TaskPlan(id = id)
        override suspend fun retryTask(todoId: String): Todo = Todo(id = todoId)
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = FeedItem(id = "f1")
        override suspend fun today(conversation: String): FeedItem = FeedItem(id = "f2")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    @Test
    fun pureModelValidatesDatesPrioritiesWatchHistoryMergeAndBatchSafety() {
        assertEquals("high", SpatialTodosModel.normalizePriority(" HIGH "))
        assertEquals("low", SpatialTodosModel.normalizePriority("Low"))
        assertEquals("", SpatialTodosModel.normalizePriority("normal"))
        assertEquals("", SpatialTodosModel.normalizePriority(null))

        assertEquals(LocalDate.of(2028, 2, 29), SpatialTodosModel.parseIsoDateStrict("2028-02-29"))
        assertNull(SpatialTodosModel.parseIsoDateStrict("2026-02-31"))
        assertNull(SpatialTodosModel.parseIsoDateStrict("2026-13-01"))
        assertNull(SpatialTodosModel.parseIsoDateStrict("2026/12/20"))

        val primaryDone = listOf(Todo(id = "t1", title = "Fresh", doneAt = "2026-12-20T09:00:00Z"))
        val history = listOf(
            Todo(id = "t1", title = "Stale duplicate", doneAt = "2026-12-20T09:00:00Z"),
            Todo(id = "t2", title = "Older", doneAt = "2026-12-18T09:00:00Z"),
            Todo(id = "t3", title = "Still open"),
        )
        val merged = SpatialTodosModel.mergeDoneHistory(primaryDone, history)
        assertEquals(listOf("t1", "t2"), merged.map { it.id })
        assertEquals("Fresh", merged.first().title)

        // Batch safety: exclude blocked, irreversible, visible_to_others, executionPermission offers.
        val safeAsk = Todo(
            id = "safe",
            title = "Safe",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:00:00Z",
                question = "Pick one",
                options = listOf(TodoDecisionOption(label = "Option A")),
            ),
        )
        val irreversibleAsk = safeAsk.copy(
            id = "irrev",
            ask = safeAsk.ask!!.copy(whyOwner = "irreversible"),
        )
        val visibleAsk = safeAsk.copy(
            id = "vis",
            ask = safeAsk.ask!!.copy(whyOwner = "visible_to_others"),
        )
        val blockedAsk = safeAsk.copy(
            id = "blk",
            ask = safeAsk.ask!!.copy(delivery = "blocked", chosen = "Option A"),
        )
        val execAsk = safeAsk.copy(
            id = "exec",
            ask = safeAsk.ask!!.copy(
                options = listOf(
                    TodoDecisionOption(
                        label = "Run shell",
                        executionPermission = TodoExecutionPermission(
                            mode = "full",
                            source = "policy",
                            revision = "r1",
                        ),
                    ),
                ),
            ),
        )
        val batchable = SpatialTodosModel.batchableDecisions(listOf(safeAsk, irreversibleAsk, visibleAsk, blockedAsk, execAsk))
        assertEquals(listOf("safe"), batchable.map { it.todoId })

        assertTrue(SpatialTodosModel.isJustFinished(Todo(id = "d1", doneAt = "2026-12-20T09:00:00Z", seenAt = null)))
        assertFalse(SpatialTodosModel.isJustFinished(Todo(id = "d2", doneAt = "2026-12-20T09:00:00Z", seenAt = "2026-12-20T09:30:00Z")))
        assertFalse(SpatialTodosModel.isJustFinished(Todo(id = "d3", doneAt = "2026-12-20T09:00:00Z", cancelledAt = "2026-12-20T09:00:00Z")))

        val activeWatch = TodoWaitWatch(
            parkAt = "2026-12-20T08:00:00Z",
            machine = "mac",
            command = "gh run watch",
            intervalS = 60,
            timeoutS = 30,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        val watchingTodo = Todo(id = "w1", wait = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = activeWatch))
        assertNotNull(SpatialTodosModel.activeWatch(watchingTodo))
        assertNull(SpatialTodosModel.activeWatch(watchingTodo.copy(wait = watchingTodo.wait!!.copy(watch = activeWatch.copy(stopped = true)))))
        assertNull(SpatialTodosModel.activeWatch(watchingTodo.copy(doneAt = "2026-12-20T10:00:00Z")))

        val redacted = SpatialTodosModel.redactError(IllegalStateException("Bearer secret-todo-token-999"), "en")
        assertFalse(redacted.contains("secret-todo-token-999"))
    }

    @Test
    fun liveCoordinatorCoversEditsDuePreservationDeleteHistoryDecisionsBatchAndWatchControls() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val watch = TodoWaitWatch(
            parkAt = "2026-12-20T08:30:00Z",
            machine = "mac-studio",
            command = "gh run watch",
            intervalS = 120,
            timeoutS = 60,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        val todo1 = Todo(
            id = "t-1",
            title = "Initial title",
            notes = "Initial notes",
            dueAt = "2026-12-20T14:30:00Z", // Timed due_at — moving day MUST preserve 14:30 UTC!
            priority = "high",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:00:00Z",
                question = "Merge PR?",
                options = listOf(TodoDecisionOption(label = "Merge"), TodoDecisionOption(label = "Wait")),
            ),
            wait = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = watch),
        )
        val todo2 = Todo(
            id = "t-2",
            title = "Beta release",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:05:00Z",
                question = "Cut beta?",
                options = listOf(TodoDecisionOption(label = "Ship"), TodoDecisionOption(label = "Hold")),
            ),
        )
        val doneTodo = Todo(id = "t-done", title = "Just finished", doneAt = "2026-12-20T09:45:00Z")

        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = listOf(todo1, todo2, doneTodo),
                    todoClosedCursors = listOf(TodoHistoryCursor(manager = null, cursor = "cur-1")),
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

        val capturedDues = mutableListOf<TodoDue>()
        val capturedBatch = mutableListOf<List<TodoDecisionBatchItem>>()
        val capturedWatchChecks = mutableListOf<Pair<String, String>>()
        val capturedWatchStops = mutableListOf<Pair<String, String>>()
        val deletedIds = mutableListOf<String>()
        val changedCount = AtomicInteger(0)

        var failHistoryOnce = true
        var watchUnsupported = false
        var gateDecisionsRead = false
        val decReadStarted = CountDownLatch(1)
        val decReadRelease = CompletableDeferred<Unit>()

        val fakeApi = FakeTasksApi(
            onPatchTodo = { id, title, notes, _ ->
                todo1.copy(id = id, title = title ?: todo1.title, notes = notes ?: todo1.notes)
            },
            onSetPriority = { id, p -> todo1.copy(id = id, priority = p.ifEmpty { null }) },
            onSetDue = { id, due ->
                synchronized(capturedDues) { capturedDues += due }
                todo1.copy(id = id).withDue(due)
            },
            onClearDue = { id -> todo1.copy(id = id).withoutDue() },
            onSetSeen = { id, seen ->
                doneTodo.copy(id = id, seenAt = if (seen) fixedNow.toString() else null)
            },
            onDelete = { id -> synchronized(deletedIds) { deletedIds += id } },
            onHistory = { cursor ->
                if (failHistoryOnce) {
                    failHistoryOnce = false
                    throw IllegalStateException("Bearer leak-token history failed")
                }
                if (cursor.cursor == "cur-1") {
                    TodoHistoryPage(
                        todos = listOf(
                            doneTodo, // duplicate of primary — must be deduplicated
                            Todo(id = "t-hist-1", title = "Hist 1", doneAt = "2026-12-19T10:00:00Z"),
                        ),
                        nextCursor = "cur-2",
                    )
                } else {
                    TodoHistoryPage(
                        todos = listOf(Todo(id = "t-hist-2", title = "Hist 2", doneAt = "2026-12-18T10:00:00Z")),
                        nextCursor = null,
                    )
                }
            },
            onDecisions = { id ->
                if (id == "t-2") throw HubFailure(HubError.Protocol, status = 404)
                if (gateDecisionsRead) {
                    decReadStarted.countDown()
                    decReadRelease.await()
                }
                listOf(
                    TodoDecision(id = "d-1", todoId = id, question = "Q1", choice = "C1", source = "manual"),
                )
            },
            onAddDecision = { id, q, c, r, sup ->
                TodoDecision(id = "d-2", todoId = id, question = q, choice = c, reason = r, supersedesId = sup, source = "manual")
            },
            onBatch = { items ->
                synchronized(capturedBatch) { capturedBatch += items }
                TodoDecisionBatchResponse(
                    results = listOf(
                        TodoDecisionBatchResult(todoId = "t-1", ok = true, status = 200),
                        TodoDecisionBatchResult(todoId = "t-2", ok = false, status = 409, error = "Bearer tok-xyz stale round"),
                    ),
                    succeeded = 1,
                    failed = 1,
                )
            },
            onCheckWatch = { id, parkAt ->
                if (watchUnsupported) throw TaskWatchUnsupportedException()
                synchronized(capturedWatchChecks) { capturedWatchChecks += (id to parkAt) }
            },
            onStopWatch = { id, parkAt ->
                synchronized(capturedWatchStops) { capturedWatchStops += (id to parkAt) }
            },
        )

        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            onTodosChanged = { changedCount.incrementAndGet() },
            apiProvider = { fakeApi },
            nowProvider = { fixedNow },
            zoneProvider = { ZoneOffset.UTC },
        )

        try {
            // 1. Inline edit title/notes + priority + timed due-date preservation + clear due + seen toggle.
            coordinator.updateTodoDetails("t-1", "Updated title", "Updated notes", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.todosWorkbench.editSaveEpoch == 1L }
            assertEquals("Updated title", state.value.hubParity.todos.first { it.id == "t-1" }.title)

            coordinator.setTodoPriority("t-1", "low", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-1" }.priority == "low" }

            coordinator.setTodoDueDay("t-1", LocalDate.of(2026, 12, 22), expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && capturedDues.isNotEmpty() }
            assertEquals(TodoDue.At(Instant.parse("2026-12-22T14:30:00Z")), capturedDues.single())

            coordinator.clearTodoDue("t-1", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-1" }.due == null }

            coordinator.setTodoSeen("t-done", true, expectedHubGen = 1L)
            awaitCondition { "t-done" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.first { it.id == "t-done" }.seenAt != null }

            // 2. Done history paging: failure preserves cursor + redacts error; retry loads 2 pages & deduplicates!
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyError != null }
            assertFalse(state.value.todosWorkbench.historyError!!.contains("leak-token"))
            assertEquals(
                "cur-1",
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).single().cursor,
            )

            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 1 }
            assertEquals(
                "cur-2",
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).single().cursor,
            )

            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 2 }
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )

            // 3. Decisions: 404 sets supported=false; write cancels gated read without stranding loading=true & marks supersededBy!
            coordinator.loadTodoDecisions("t-2", expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.decisionsByTodoId["t-2"]?.loaded == true }
            assertFalse(state.value.todosWorkbench.decisionsByTodoId["t-2"]!!.supported)

            coordinator.loadTodoDecisions("t-1", expectedHubGen = 1L)
            awaitCondition { state.value.todosWorkbench.decisionsByTodoId["t-1"]?.loaded == true }
            assertEquals("d-1", state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.single().id)

            gateDecisionsRead = true
            coordinator.loadTodoDecisions("t-1", force = true, expectedHubGen = 1L)
            assertTrue(decReadStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.loading)
            coordinator.addTodoDecision("t-1", "Q1", "C2", "Better reason", supersedesId = "d-1", expectedHubGen = 1L)
            assertFalse("Write cancelling read must clear loading immediately", state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.loading)
            awaitCondition { state.value.todosWorkbench.decisionsByTodoId["t-1"]?.adding == false && state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.size == 2 }
            assertEquals("d-2", state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.first().supersededBy)
            gateDecisionsRead = false

            // 4. Batch pending decisions: sends expectedAskId/expectedAskedAt, clears ONLY succeeded draft, redacts 409 error!
            val candidates = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos)
            assertEquals(2, candidates.size)
            val c1 = candidates.first { it.todoId == "t-1" }
            val c2 = candidates.first { it.todoId == "t-2" }
            coordinator.stageBatchDecisionOption(c1.roundKey, "Merge", expectedHubGen = 1L)
            coordinator.stageBatchDecisionReply(c2.roundKey, "Ship next week", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.submittingBatch && state.value.todosWorkbench.batchResultsByRoundKey.isNotEmpty() }
            assertEquals(SpatialTodoNoticeKind.BatchPartial, state.value.todosWorkbench.feedback?.noticeKind)
            assertNull("Succeeded round draft must be cleared", state.value.todosWorkbench.batchDraftsByRoundKey[c1.roundKey])
            assertNotNull("Failed 409 round draft must be preserved", state.value.todosWorkbench.batchDraftsByRoundKey[c2.roundKey])
            assertNull("Succeeded round must not retain error entry", state.value.todosWorkbench.batchResultsByRoundKey[c1.roundKey])
            assertFalse(state.value.todosWorkbench.batchResultsByRoundKey[c2.roundKey]!!.error.orEmpty().contains("tok-xyz"))
            val sent = capturedBatch.single()
            assertEquals("Merge", sent.first { it.todoId == "t-1" }.option)
            assertEquals(c1.askedAt, sent.first { it.todoId == "t-1" }.expectedAskedAt)
            assertEquals("Ship next week", sent.first { it.todoId == "t-2" }.reply)
            assertTrue(changedCount.get() >= 1)

            // 5. Watch controls: mismatched parkAt ignored; matching parkAt echoed verbatim; unsupported maps cleanly.
            coordinator.checkTaskWatch("t-1", "wrong-park-at", expectedHubGen = 1L)
            assertTrue(capturedWatchChecks.isEmpty())
            coordinator.checkTaskWatch("t-1", watch.parkAt, expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && capturedWatchChecks.size == 1 }
            assertEquals("t-1" to watch.parkAt, capturedWatchChecks.single())

            watchUnsupported = true
            coordinator.checkTaskWatch("t-1", watch.parkAt, expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.todosWorkbench.feedback?.noticeKind == SpatialTodoNoticeKind.Unsupported }

            coordinator.stopTaskWatch("t-1", watch.parkAt, expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && capturedWatchStops.size == 1 }
            assertEquals("t-1" to watch.parkAt, capturedWatchStops.single())

            // 6. Delete removes from primary + clears decisions entry.
            coordinator.deleteTodo("t-1", expectedHubGen = 1L)
            awaitCondition { "t-1" !in state.value.todosWorkbench.mutatingTodoIds && state.value.hubParity.todos.none { it.id == "t-1" } }
            assertEquals(listOf("t-1"), deletedIds)
            assertNull(state.value.todosWorkbench.decisionsByTodoId["t-1"])
        } finally {
            decReadRelease.complete(Unit)
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun demoModeSupportsFullDeepTodosEditingHistoryDecisionsBatchAndWatchFlows() {
        val lock = Any()
        val fixedNow = Instant.parse("2026-12-20T10:00:00Z")
        val demoWatch = TodoWaitWatch(
            parkAt = "2026-12-20T09:00:00Z",
            machine = "mac-studio",
            command = "gh run watch",
            intervalS = 300,
            timeoutS = 60,
            trigger = TodoWaitWatchTrigger.ExitCode,
            exitCode = 0,
            risk = TodoWaitWatchRisk.Low,
        )
        val demoTodos = listOf(
            Todo(
                id = "demo-todo-1",
                title = "Review PR",
                priority = "high",
                ask = TodoAsk(
                    outcome = "decide",
                    askedAt = "2026-12-20T09:10:00Z",
                    question = "Approve?",
                    options = listOf(TodoDecisionOption(label = "Approve")),
                ),
            ),
            Todo(
                id = "demo-todo-4",
                title = "Watch CI",
                wait = TodoWait(kind = TodoWaitKind.ExternalEvent, watch = demoWatch),
            ),
            Todo(id = "demo-todo-3", title = "Ship notes", doneAt = "2026-12-19T10:00:00Z"),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = demoTodos,
                    todoClosedCursors = listOf(TodoHistoryCursor(null, "demo-page-1")),
                ),
            ),
        )
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)

        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeTasksApiLocked = { null },
            nowProvider = { fixedNow },
            zoneProvider = { ZoneOffset.UTC },
        )

        try {
            coordinator.updateTodoDetails("demo-todo-1", "Review PR #42", "Looks clean")
            assertEquals("Review PR #42", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.title)

            coordinator.setTodoPriority("demo-todo-1", "low")
            assertEquals("low", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.priority)

            coordinator.setTodoDueDay("demo-todo-1", LocalDate.of(2026, 12, 25))
            assertEquals("2026-12-25", state.value.hubParity.todos.first { it.id == "demo-todo-1" }.dueDate)
            coordinator.clearTodoDue("demo-todo-1")
            assertNull(state.value.hubParity.todos.first { it.id == "demo-todo-1" }.due)

            coordinator.setTodoSeen("demo-todo-3", true)
            assertNotNull(state.value.hubParity.todos.first { it.id == "demo-todo-3" }.seenAt)

            coordinator.loadMoreDoneHistory()
            assertEquals(2, state.value.todosWorkbench.historyTodos.size)
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )

            coordinator.loadTodoDecisions("demo-todo-1")
            assertEquals(1, state.value.todosWorkbench.decisionsByTodoId["demo-todo-1"]!!.items.size)
            coordinator.addTodoDecision("demo-todo-1", "Rollout?", "Canary first", supersedesId = "demo-dec-1")
            val decs = state.value.todosWorkbench.decisionsByTodoId["demo-todo-1"]!!.items
            assertEquals(2, decs.size)
            assertFalse(decs.first().isCurrent)

            val candidate = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos).single()
            coordinator.stageBatchDecisionOption(candidate.roundKey, "Approve")
            coordinator.submitStagedBatchDecisions()
            assertNull(state.value.hubParity.todos.first { it.id == "demo-todo-1" }.ask)

            coordinator.checkTaskWatch("demo-todo-4", demoWatch.parkAt)
            assertEquals(fixedNow.toString(), state.value.hubParity.todos.first { it.id == "demo-todo-4" }.wait?.watch?.observation?.checkedAt)
            coordinator.stopTaskWatch("demo-todo-4", demoWatch.parkAt)
            assertEquals(true, state.value.hubParity.todos.first { it.id == "demo-todo-4" }.wait?.watch?.stopped)

            coordinator.deleteTodo("demo-todo-3")
            assertTrue(state.value.hubParity.todos.none { it.id == "demo-todo-3" })
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun wave35StringsMaintainStrictTrilingualParityAndBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val keyRegex = Regex("""name="(spacepro_(?:todo|demo_todo)_[a-z0-9_]+)"""")
        val enKeys = keyRegex.findAll(en).map { it.groupValues[1] }.toSet()
        val zhKeys = keyRegex.findAll(zh).map { it.groupValues[1] }.toSet()
        val jaKeys = keyRegex.findAll(ja).map { it.groupValues[1] }.toSet()
        assertTrue("Expected Wave 35 todo strings to be defined", enKeys.size >= 75)
        assertEquals("zh must match en Wave 35 keys exactly", enKeys, zhKeys)
        assertEquals("ja must match en Wave 35 keys exactly", enKeys, jaKeys)

        // Strict Persona server branding & Japanese ToDo terminology parity across all 3 locales.
        assertTrue(en.contains("To-do updated on the Persona server."))
        assertTrue(zh.contains("已在 Persona 服务器更新该待办。"))
        assertTrue(ja.contains("Persona サーバー上の ToDo を更新しました。"))
        assertTrue(en.contains("Delete this to-do permanently from the Persona server?"))
        assertTrue(zh.contains("确定从 Persona 服务器永久删除此待办吗？"))
        assertTrue(ja.contains("この ToDo を Persona サーバーから完全に削除しますか？"))
    }

    @Test
    fun historyCursorProgressSurvivesParityRefreshesAndMultiManagerShifts() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val initialCursors = listOf(
            TodoHistoryCursor("mgr-a", "a-1"),
            TodoHistoryCursor("mgr-b", "b-1"),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = listOf(Todo(id = "primary-done", title = "Primary", doneAt = "2026-12-20T09:00:00Z")),
                    todoClosedCursors = initialCursors,
                ),
            ),
        )
        val requestedCursors = mutableListOf<TodoHistoryCursor>()
        val fakeApi = FakeTasksApi(
            onHistory = { cursor ->
                synchronized(requestedCursors) { requestedCursors += cursor }
                when (cursor) {
                    TodoHistoryCursor("mgr-a", "a-1") -> {
                        // Simulate a concurrent parity refresh that removes mgr-a from the head while mgr-a is in flight.
                        state.value = state.value.copy(
                            hubParity = state.value.hubParity.copy(
                                todoClosedCursors = listOf(
                                    TodoHistoryCursor("mgr-b", "b-1"),
                                    TodoHistoryCursor("mgr-a", "a-1"),
                                ),
                            ),
                        )
                        TodoHistoryPage(
                            todos = listOf(Todo(id = "hist-a1", title = "A1", doneAt = "2026-12-19T10:00:00Z")),
                            nextCursor = "a-2",
                        )
                    }
                    TodoHistoryCursor("mgr-b", "b-1") -> TodoHistoryPage(
                        // Duplicate only — must emit HistoryUpToDate instead of silently leaving feedback unchanged.
                        todos = listOf(Todo(id = "primary-done", title = "Primary", doneAt = "2026-12-20T09:00:00Z")),
                        nextCursor = null,
                    )
                    TodoHistoryCursor("mgr-a", "a-2") -> TodoHistoryPage(
                        todos = listOf(Todo(id = "hist-a2", title = "A2", doneAt = "2026-12-18T10:00:00Z")),
                        nextCursor = null,
                    )
                    else -> TodoHistoryPage(emptyList(), nextCursor = null)
                }
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            // Page 1 consumes mgr-a/a-1 -> advances mgr-a to a-2 WITHOUT dropping mgr-b/b-1!
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 1 }
            // Simulate a full stateless server parity refresh resetting todoClosedCursors back to initialCursors.
            state.value = state.value.copy(hubParity = state.value.hubParity.copy(todoClosedCursors = initialCursors))
            val effectiveAfterRefresh = SpatialTodosModel.effectiveClosedCursors(
                state.value.hubParity.todoClosedCursors,
                state.value.todosWorkbench.historyCursorProgress,
            )
            assertEquals(
                listOf(TodoHistoryCursor("mgr-a", "a-2"), TodoHistoryCursor("mgr-b", "b-1")),
                effectiveAfterRefresh,
            )

            // Next tap fetches mgr-a/a-2 (NOT mgr-a/a-1 again!).
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 2 }
            assertEquals(
                listOf(TodoHistoryCursor("mgr-b", "b-1")),
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ),
            )

            // Final tap fetches mgr-b/b-1 which returns only duplicates -> surfaces HistoryUpToDate feedback!
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.feedback?.noticeKind == SpatialTodoNoticeKind.HistoryUpToDate }
            assertEquals(
                listOf(
                    TodoHistoryCursor("mgr-a", "a-1"),
                    TodoHistoryCursor("mgr-a", "a-2"),
                    TodoHistoryCursor("mgr-b", "b-1"),
                ),
                requestedCursors,
            )
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun addingDecisionDuringFirstInFlightReadRehydratesFullServerLog() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(Todo(id = "t-1", title = "Task 1"))),
            ),
        )
        val firstReadStarted = CountDownLatch(1)
        val firstReadGate = CompletableDeferred<Unit>()
        val readCalls = AtomicInteger(0)
        val serverDecisions = mutableListOf(
            TodoDecision(id = "d-old", todoId = "t-1", question = "Old Q", choice = "Old C", source = "manual"),
        )
        val fakeApi = FakeTasksApi(
            onDecisions = { _ ->
                if (readCalls.incrementAndGet() == 1) {
                    firstReadStarted.countDown()
                    firstReadGate.await()
                }
                synchronized(serverDecisions) { serverDecisions.toList() }
            },
            onAddDecision = { id, q, c, r, sup ->
                val created = TodoDecision(
                    id = "d-new",
                    todoId = id,
                    question = q,
                    choice = c,
                    reason = r,
                    supersedesId = sup,
                    source = "manual",
                )
                synchronized(serverDecisions) { serverDecisions += created }
                created
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            coordinator.loadTodoDecisions("t-1", expectedHubGen = 1L)
            assertTrue(firstReadStarted.await(2, TimeUnit.SECONDS))
            assertFalse(state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.loaded)

            // Save a new decision BEFORE the initial read finishes: must re-hydrate instead of truncating to [d-new].
            coordinator.addTodoDecision("t-1", "New Q", "New C", expectedHubGen = 1L)
            awaitCondition {
                val entry = state.value.todosWorkbench.decisionsByTodoId["t-1"]
                entry != null && !entry.adding && !entry.loading && entry.loaded && entry.items.size == 2
            }
            val ids = state.value.todosWorkbench.decisionsByTodoId["t-1"]!!.items.map { it.id }
            assertEquals(listOf("d-old", "d-new"), ids)
            assertTrue("Expected re-hydration read after preempted first load", readCalls.get() >= 2)
        } finally {
            firstReadGate.complete(Unit)
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun reopeningPagedInHistoryTodoRehomesItAndRollsBackOnFailure() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val histTodo = Todo(id = "t-hist-1", title = "Older done", doneAt = "2026-12-18T10:00:00Z")
        val primaryTodo = Todo(id = "t-open", title = "Open")
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(primaryTodo)),
                todosWorkbench = SpatialTodosWorkbenchState(historyTodos = listOf(histTodo)),
            ),
        )
        var failNextPatch = true
        val patchedCalls = mutableListOf<Pair<String, Boolean?>>()
        val fakeApi = FakeTasksApi(
            onPatchTodo = { id, _, _, done ->
                synchronized(patchedCalls) { patchedCalls += (id to done) }
                if (failNextPatch) {
                    failNextPatch = false
                    throw IllegalStateException("transient 500")
                }
                histTodo.copy(doneAt = if (done == true) "2026-12-20T10:00:00Z" else null, reopenedAt = "2026-12-20T10:00:00Z")
            },
        )
        val parity = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { fakeApi },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> true },
            onSelectAssistantSession = { _, _, _ -> },
        )
        try {
            // 1. Failed reopen rolls back cleanly into historyTodos and removes from primary.
            parity.setTodoDone("t-hist-1", done = false)
            awaitCondition { "t-hist-1" !in state.value.mutatingTodoIds && state.value.bannerNotice != null }
            assertTrue(state.value.hubParity.todos.none { it.id == "t-hist-1" })
            assertEquals(listOf("t-hist-1"), state.value.todosWorkbench.historyTodos.map { it.id })

            // 2. Successful reopen removes from historyTodos and re-homes open row in hubParity.todos.
            parity.setTodoDone("t-hist-1", done = false)
            awaitCondition { "t-hist-1" !in state.value.mutatingTodoIds && state.value.hubParity.todos.any { it.id == "t-hist-1" } }
            assertFalse(state.value.hubParity.todos.first { it.id == "t-hist-1" }.isDone)
            assertTrue(state.value.todosWorkbench.historyTodos.none { it.id == "t-hist-1" })
            assertEquals(listOf("t-hist-1" to false, "t-hist-1" to false), patchedCalls)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun batchResultsAreRoundScopedAndClearedOnWholesaleFailure() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val askRound1 = TodoAsk(
            outcome = "decide",
            askedAt = "2026-12-20T09:00:00Z",
            question = "Round 1?",
            options = listOf(TodoDecisionOption(label = "Opt A")),
        )
        val askRound2 = TodoAsk(
            outcome = "decide",
            askedAt = "2026-12-20T09:05:00Z",
            question = "Round 2?",
            options = listOf(TodoDecisionOption(label = "Opt B")),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(Todo(id = "t-1", title = "Task 1", ask = askRound1))),
            ),
        )
        var failWholesale = false
        val fakeApi = FakeTasksApi(
            onBatch = { _ ->
                if (failWholesale) throw IllegalStateException("gateway timeout")
                TodoDecisionBatchResponse(
                    results = listOf(TodoDecisionBatchResult(todoId = "t-1", ok = false, status = 409, error = "stale round")),
                    succeeded = 0,
                    failed = 1,
                )
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            val round1 = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos).single()
            coordinator.stageBatchDecisionOption(round1.roundKey, "Opt A", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.submittingBatch && round1.roundKey in state.value.todosWorkbench.batchResultsByRoundKey }

            // Refresh swaps t-1 to askRound2 -> new roundKey MUST NOT inherit round1's 409 error!
            state.value = state.value.copy(
                hubParity = HubParitySnapshot(todos = listOf(Todo(id = "t-1", title = "Task 1", ask = askRound2))),
            )
            val round2 = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos).single()
            assertNull(state.value.todosWorkbench.batchResultsByRoundKey[round2.roundKey])

            // Wholesale failure on round2 clears stale batchResultsByRoundKey cleanly.
            failWholesale = true
            coordinator.stageBatchDecisionOption(round2.roundKey, "Opt B", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.submittingBatch && state.value.todosWorkbench.feedback?.isError == true }
            assertTrue(state.value.todosWorkbench.batchResultsByRoundKey.isEmpty())
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun multiManagerBatchDecisionsGroupByOwningManagerWithRequestManager() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val defaultTodo = Todo(
            id = "t-default",
            title = "Default manager task",
            manager = null,
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:00:00Z",
                question = "Approve default?",
                options = listOf(TodoDecisionOption(label = "Yes")),
            ),
        )
        val secondaryTodo = Todo(
            id = "t-ops",
            title = "Ops manager task",
            manager = "ops-mgr",
            ask = TodoAsk(
                outcome = "decide",
                askedAt = "2026-12-20T09:05:00Z",
                question = "Approve ops?",
                options = listOf(TodoDecisionOption(label = "Deploy")),
            ),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(todos = listOf(defaultTodo, secondaryTodo)),
            ),
        )
        val observedCalls = mutableListOf<Pair<String, List<String>>>()
        val fakeApi = FakeTasksApi(
            onBatch = { items ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(observedCalls) { observedCalls += (mgr to items.map { it.todoId }) }
                TodoDecisionBatchResponse(
                    results = items.map { TodoDecisionBatchResult(todoId = it.todoId, ok = true, status = 200) },
                    succeeded = items.size,
                    failed = 0,
                )
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            val candidates = SpatialTodosModel.batchableDecisions(state.value.hubParity.todos)
            assertEquals(2, candidates.size)
            val cDef = candidates.first { it.todoId == "t-default" }
            val cOps = candidates.first { it.todoId == "t-ops" }
            coordinator.stageBatchDecisionOption(cDef.roundKey, "Yes", expectedHubGen = 1L)
            coordinator.stageBatchDecisionOption(cOps.roundKey, "Deploy", expectedHubGen = 1L)
            coordinator.submitStagedBatchDecisions(expectedHubGen = 1L)
            awaitCondition {
                !state.value.todosWorkbench.submittingBatch &&
                    state.value.todosWorkbench.feedback?.noticeKind == SpatialTodoNoticeKind.BatchSubmitted
            }
            assertEquals(
                listOf("" to listOf("t-default"), "ops-mgr" to listOf("t-ops")),
                observedCalls,
            )
            assertEquals(2, state.value.todosWorkbench.feedback?.count)
            assertTrue(state.value.todosWorkbench.batchDraftsByRoundKey.isEmpty())
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun serverClosedWindowShiftResetsExhaustedHistoryCursorProgress() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    todos = listOf(Todo(id = "t-done-1", title = "Done 1", doneAt = "2026-12-20T09:00:00Z")),
                    todoClosedCursors = listOf(TodoHistoryCursor("mgr-a", "anchor-1")),
                ),
            ),
        )
        val fakeApi = FakeTasksApi(
            onHistory = { cursor ->
                if (cursor.cursor == "anchor-1") {
                    TodoHistoryPage(
                        todos = listOf(Todo(id = "hist-1", title = "Old 1", doneAt = "2026-12-18T10:00:00Z")),
                        nextCursor = null,
                    )
                } else {
                    TodoHistoryPage(
                        todos = listOf(Todo(id = "hist-new", title = "Newly excluded", doneAt = "2026-12-19T12:00:00Z")),
                        nextCursor = null,
                    )
                }
            },
        )
        val coordinator = SpatialTodosCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeTasksApiLocked = { null },
            apiProvider = { fakeApi },
        )
        try {
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 1 }
            // Same server anchor stays exhausted.
            assertTrue(
                SpatialTodosModel.effectiveClosedCursors(
                    listOf(TodoHistoryCursor("mgr-a", "anchor-1")),
                    state.value.todosWorkbench.historyCursorProgress,
                ).isEmpty(),
            )
            // Server closed window shifts to a new start cursor -> MUST reset so newly excluded rows are reachable!
            state.value = state.value.copy(
                hubParity = state.value.hubParity.copy(
                    todoClosedCursors = listOf(TodoHistoryCursor("mgr-a", "anchor-2")),
                ),
            )
            assertEquals(
                listOf(TodoHistoryCursor("mgr-a", "anchor-2")),
                SpatialTodosModel.effectiveClosedCursors(
                    state.value.hubParity.todoClosedCursors,
                    state.value.todosWorkbench.historyCursorProgress,
                ),
            )
            coordinator.loadMoreDoneHistory(expectedHubGen = 1L)
            awaitCondition { !state.value.todosWorkbench.historyLoading && state.value.todosWorkbench.historyTodos.size == 2 }
            assertTrue(state.value.todosWorkbench.historyTodos.any { it.id == "hist-new" })
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }
}
