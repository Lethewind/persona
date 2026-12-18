package persona.feature.agents

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import java.time.ZoneOffset
import java.util.Locale
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchResponse
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.CoreTasksApi
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import persona.core.contracts.api.TaskAddress
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.MachineID
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.SessionID
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TodoAskAnswer
import persona.core.contracts.generated.TodoAskAnswerOutcome
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoAskOutcome
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoDecisionTerminal
import persona.core.contracts.generated.TodoLine
import persona.core.contracts.generated.TodoLineArg
import persona.core.contracts.generated.TodoLineKey
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.PendingDecisionItem
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TodoAnswerDeliveryTracker
import persona.core.domain.tasks.TodoDecisionsSource
import persona.core.domain.tasks.pendingDecisionItems
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.feature.agents.taskskernel.CoreTaskAskCard
import persona.feature.agents.taskskernel.CoreTaskAskCardHost
import persona.feature.agents.taskskernel.CoreTaskDetailOverlayState
import persona.feature.agents.taskskernel.CoreTasksController

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class BlockedRoundAgentsUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun coreTaskAskCardBlockedRoundHidesOptionsAndCustomReplyAndInvokesOnlyBlockedActions() {
        val chosen = "**Ryokan** `Hanami`"
        val askedAt = "2026-12-10T09:00:00Z"
        val ask = TodoAsk(
            outcome = "decide",
            verdict = "Which ryokan?",
            question = "Which ryokan should we book?",
            askedAt = askedAt,
            recommend = chosen,
            options = listOf(
                TodoDecisionOption(label = chosen, leadsTo = "Books Hanami"),
                TodoDecisionOption(label = "Kaede", leadsTo = "Books Kaede"),
            ),
            delivery = "blocked",
            chosen = chosen,
            resumeTerminal = TodoDecisionTerminal(MachineID("m-1"), SessionID("s-1")),
        )
        val askAnswers = mutableListOf<Pair<String, TodoAskAnswer>>()
        var terminalClicks = 0

        rule.setContent {
            PersonaTheme {
                CoreTaskAskCard(
                    ask = ask,
                    canWrite = true,
                    canDismiss = true,
                    busy = false,
                    onAccept = {},
                    onAnswerAsk = { id, input -> askAnswers += id to input },
                    onAnswerAskText = { _, _ -> false },
                    onDismissDecision = {},
                    onOpenTerminal = { terminalClicks++ },
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("core-detail-ask-blocked-chosen").assertIsDisplayed().assertTextContains(chosen, substring = true)
        // Regular option buttons, fixed responses, decide later, and free-text reply MUST NOT exist.
        rule.onNodeWithTag("core-detail-ask-option-0").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-option-1").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-decide-yourself").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-explain-first").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-not-what-i-asked").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-dismiss").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-reply-input").assertDoesNotExist()

        rule.onNodeWithTag("core-detail-ask-blocked-send-again").assertIsDisplayed().performClick()
        rule.onNodeWithTag("core-detail-ask-blocked-open-terminal").assertIsDisplayed().performClick()
        rule.onNodeWithTag("core-detail-ask-blocked-dont-handle").assertIsDisplayed().performClick()

        assertEquals(1, terminalClicks)
        assertEquals(2, askAnswers.size)
        assertEquals("todo:decision@$askedAt", askAnswers[0].first)
        assertEquals(TodoAskAnswer(option = chosen), askAnswers[0].second)
        assertEquals("todo:decision@$askedAt", askAnswers[1].first)
        assertEquals(TodoAskAnswer(outcome = TodoAskAnswerOutcome.DECLINE), askAnswers[1].second)
    }

    @Test fun todoViewLineFormatterShowsBlockedRecordedAnswerInsteadOfRecommendation() {
        val res = ApplicationProvider.getApplicationContext<android.content.Context>().resources
        val chosen = "Ryokan `Hanami`"
        val formatted = formatTodoViewLine(
            res = res,
            line = TodoLine(
                key = TodoLineKey.Decision.raw,
                args = mapOf(
                    TodoLineArg.TEXT to "Which ryokan?",
                    TodoLineArg.RECOMMEND to "Kaede",
                ),
            ),
            since = null,
            closedReason = null,
            asks = listOf(
                OwnerAsk(
                    id = "todo:decision@2026-12-10T09:00:00Z",
                    kind = "decision",
                    home = "todo",
                    round = "2026-12-10T09:00:00Z",
                    delivery = "blocked",
                    chosen = chosen,
                ),
            ),
            canWait = false,
            supervisorHandling = false,
            now = Instant.parse("2026-12-10T10:00:00Z"),
            zone = ZoneOffset.UTC,
            locale = Locale.US,
        )
        assertEquals(TodoViewLineTone.Needs, formatted?.tone)
        assertTrue(formatted?.rest.orEmpty().contains(chosen))
        assertTrue(!formatted?.rest.orEmpty().contains("Recommended"))
    }

    @Test fun decisionQueueSheetBlockedItemHidesOptionsAndSurfaces409AnswerRecorded() {
        val chosen = "Ryokan Hanami"
        val askedAt = "2026-12-10T09:00:00Z"
        val hubError = "Already recorded \"Ryokan Hanami\"; send it again."
        val todo = Todo(
            id = "todo-q1",
            title = "Book Kyoto ryokan",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Which ryokan?",
                askedAt = askedAt,
                delivery = "blocked",
                chosen = chosen,
                resumeTerminal = TodoDecisionTerminal(MachineID("m-q"), SessionID("s-q")),
                options = listOf(
                    TodoDecisionOption(label = chosen),
                    TodoDecisionOption(label = "Kaede"),
                ),
            ),
        )
        val items: List<PendingDecisionItem> = pendingDecisionItems(listOf(todo))
        assertEquals(1, items.size)
        assertTrue(items.single().isBlocked)
        assertTrue(items.single().options.isEmpty())

        var failNextResend = true
        val declinedCalls = mutableListOf<Pair<String, String>>()
        val source = object : TodoDecisionsSource {
            override suspend fun decisions(todoId: String): List<TodoDecision> = emptyList()
            override suspend fun addDecision(todoId: String, question: String, choice: String, reason: String, supersedesId: String): TodoDecision = error("unused")
            override suspend fun submitDecisionBatch(items: List<TodoDecisionBatchItem>) = TodoDecisionBatchResponse()
            override suspend fun resendBlockedDecision(
                todoId: String,
                askedAt: String,
                chosen: String,
                manager: String?,
                askId: String?,
            ): TaskAnswerDelivery {
                if (failNextResend) {
                    throw HubFailure(HubError.Server, message = hubError, status = 409, code = "answer_recorded", retryable = false, delivered = "none")
                }
                return TaskAnswerDelivery.Delivered
            }
            override suspend fun declineBlockedDecision(todoId: String, askId: String, manager: String?): TodoAskAnswered {
                declinedCalls += todoId to askId
                return TodoAskAnswered(ask = askId, outcome = TodoAskOutcome.ANSWERED, delivered = "none")
            }
        }
        val state = DecisionQueueState(source).apply { openQueue(DecisionQueueMode.Focus) }
        var openedTerminal: SessionKey? = null

        rule.setContent {
            PersonaTheme {
                DecisionQueueSheet(
                    state = state,
                    items = items,
                    onOpenTodo = {},
                    onOpenTerminal = { openedTerminal = it },
                )
            }
        }
        rule.waitForIdle()

        // No options, no custom reply box, no Decide button.
        rule.onNodeWithTag("decision-queue-option-todo-q1-Kaede").assertDoesNotExist()
        rule.onNodeWithTag("decision-queue-focus-reply").assertDoesNotExist()
        rule.onNodeWithTag("decision-queue-decide").assertDoesNotExist()

        // 409 answer_recorded surfaces Hub's message verbatim.
        rule.onNodeWithTag("decision-queue-blocked-todo-q1-send-again").assertIsDisplayed().performClick()
        rule.waitForIdle()
        rule.onNodeWithText(hubError, substring = true).assertIsDisplayed()

        // Don't handle calls declineBlockedDecision.
        rule.onNodeWithTag("decision-queue-blocked-todo-q1-dont-handle").assertIsDisplayed().performClick()
        rule.waitForIdle()
        assertEquals(listOf("todo-q1" to "todo:decision@$askedAt"), declinedCalls)

        // Open terminal callback verified when reopened.
        state.openQueue(DecisionQueueMode.Focus)
        rule.waitForIdle()
        rule.onNodeWithTag("decision-queue-blocked-todo-q1-open-terminal").assertIsDisplayed().performClick()
        assertEquals(SessionKey("m-q", "s-q"), openedTerminal)
    }

    @Test fun decisionQueueStateTracksResendingAndDecliningPerRoundAndForwardsAskId() = runTest {
        val gate = CompletableDeferred<Unit>()
        val capturedAskIds = mutableListOf<String?>()
        val stepAskId = "step:s1/todo:decision@2026-12-10T10:00:00Z"
        val item = PendingDecisionItem(
            todoId = "todo-step",
            title = "Step blocked",
            askId = stepAskId,
            askedAt = "2026-12-10T10:00:00Z",
            ask = TodoAsk(outcome = "decide", verdict = "Which?", askedAt = "2026-12-10T10:00:00Z", delivery = "blocked", chosen = "Hanami"),
            blockedChoice = "Hanami",
        )
        val source = object : TodoDecisionsSource {
            override suspend fun decisions(todoId: String): List<TodoDecision> = emptyList()
            override suspend fun addDecision(todoId: String, question: String, choice: String, reason: String, supersedesId: String): TodoDecision = error("unused")
            override suspend fun resendBlockedDecision(
                todoId: String,
                askedAt: String,
                chosen: String,
                manager: String?,
                askId: String?,
            ): TaskAnswerDelivery {
                capturedAskIds += askId
                gate.await()
                return TaskAnswerDelivery.Delivered
            }
            override suspend fun declineBlockedDecision(todoId: String, askId: String, manager: String?): TodoAskAnswered {
                gate.await()
                return TodoAskAnswered(ask = askId, outcome = TodoAskOutcome.ANSWERED, delivered = "none")
            }
        }
        val state = DecisionQueueState(source).apply { openQueue(DecisionQueueMode.Batch) }
        val declineGate = CompletableDeferred<Unit>()
        val declineSource = object : TodoDecisionsSource by source {
            override suspend fun declineBlockedDecision(todoId: String, askId: String, manager: String?): TodoAskAnswered {
                declineGate.await()
                return TodoAskAnswered(ask = askId, outcome = TodoAskOutcome.ANSWERED, delivered = "none")
            }
        }
        val declineState = DecisionQueueState(declineSource).apply { openQueue(DecisionQueueMode.Batch) }

        val resendJob = launch { state.resendBlocked(item, listOf(item), "err") }
        testScheduler.runCurrent()
        assertEquals(item.roundKey, state.activeBlockedRoundKey)
        assertEquals(DecisionQueueState.BlockedRoundAction.Resending, state.activeBlockedAction)
        gate.complete(Unit)
        resendJob.join()
        assertEquals(listOf(stepAskId), capturedAskIds)
        assertFalse(state.submitting)
        assertEquals(null, state.activeBlockedAction)

        val declineJob = launch { declineState.declineBlocked(item, listOf(item), "err") }
        testScheduler.runCurrent()
        assertEquals(item.roundKey, declineState.activeBlockedRoundKey)
        assertEquals(DecisionQueueState.BlockedRoundAction.Declining, declineState.activeBlockedAction)
        declineGate.complete(Unit)
        declineJob.join()
        assertFalse(declineState.submitting)
        assertEquals(null, declineState.activeBlockedAction)
    }

    @Test fun coreTaskAskCardHostCapturesRecordedRefusalWithDialogAndTerminal() {
        val chosen = "**Ryokan** `Hanami`"
        val askedAt = "2026-12-10T09:00:00Z"
        val ask = TodoAsk(
            outcome = "decide",
            verdict = "Which ryokan?",
            question = "Which ryokan should we book?",
            askedAt = askedAt,
            options = listOf(
                TodoDecisionOption(label = chosen),
                TodoDecisionOption(label = "Kaede"),
            ),
        )
        val fakeApi = object : CoreTasksApi {
            override suspend fun answerAsk(
                address: TaskAddress,
                askId: String,
                input: TodoAskAnswer,
                operationId: String,
            ): TodoAskAnswered {
                throw HubFailure(
                    kind = HubError.Server,
                    message = "Terminal dialog open",
                    status = 409,
                    code = "delivery_blocked",
                    retryable = false,
                    delivered = "none",
                    dialog = "Trust workspace?",
                    recorded = true,
                    machineId = "m-ref",
                    sessionId = "s-ref",
                )
            }
            override suspend fun list(
                manager: TaskManagerID,
                query: persona.core.contracts.api.CoreTaskQuery,
                cursor: persona.core.contracts.generated.TaskPageCursor?,
                ifNoneMatch: String?,
            ) = error("unused")
            override suspend fun revision(
                manager: TaskManagerID,
                ifNoneMatch: persona.core.contracts.api.TaskRevision?,
            ) = error("unused")
            override suspend fun detail(address: TaskAddress) = error("unused")
            override suspend fun timeline(address: TaskAddress) = error("unused")
            override suspend fun image(address: TaskAddress, imageId: String) = ByteArray(0)
            override suspend fun create(manager: TaskManagerID, input: persona.core.contracts.api.CoreTaskCreate, operationId: String) = error("unused")
            override suspend fun patch(address: TaskAddress, input: persona.core.contracts.api.CoreTaskPatch) = error("unused")
            override suspend fun delete(address: TaskAddress) = error("unused")
            override suspend fun setSeen(address: TaskAddress, seen: Boolean) = error("unused")
            override suspend fun setQuiet(address: TaskAddress, quiet: Boolean) = error("unused")
            override suspend fun accept(address: TaskAddress, input: persona.core.contracts.api.CoreTaskAccept) = error("unused")
            override suspend fun doneCheck(address: TaskAddress, apply: Boolean) = error("unused")
            override suspend fun retry(address: TaskAddress, input: persona.core.contracts.api.CoreTaskRetry) = error("unused")
            override suspend fun blockers(address: TaskAddress) = error("unused")
            override suspend fun addBlocker(address: TaskAddress, blocker: persona.core.contracts.api.CoreTaskBlocker) = error("unused")
            override suspend fun satisfyBlocker(address: TaskAddress, blockerId: persona.core.contracts.generated.TodoBlockerID) = error("unused")
            override suspend fun removeBlocker(address: TaskAddress, blockerId: persona.core.contracts.generated.TodoBlockerID) = error("unused")
        }
        val address = TaskAddress(TaskManagerID("mgr"), TaskID("task-1"))
        val controller = CoreTasksController(TaskManagerID("mgr"), fakeApi).apply { canWrite = true }
        val overlays = CoreTaskDetailOverlayState()
        var openedTerminal: SessionKey? = null
        var surfacedActionError: String? = null

        rule.setContent {
            PersonaTheme {
                CoreTaskAskCardHost(
                    address = address,
                    controller = controller,
                    ask = ask,
                    agents = emptyList(),
                    reviewAt = askedAt,
                    isDecisionAsk = true,
                    canWrite = true,
                    busy = false,
                    overlays = overlays,
                    acceptedToast = "Accepted",
                    fallbackError = "Failed",
                    onActionError = { surfacedActionError = it },
                    onAnsweredFeedback = { _, _, _ -> },
                    onDismissDecision = {},
                    onOpenTerminal = { openedTerminal = it },
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithTag("core-detail-ask-option-0").assertIsDisplayed().performClick()
        rule.waitForIdle()

        assertEquals(null, surfacedActionError)
        rule.onNodeWithTag("core-detail-ask-blocked-chosen").assertIsDisplayed().assertTextContains(chosen, substring = true)
        rule.onNodeWithTag("core-detail-ask-blocked-dialog").assertIsDisplayed().assertTextContains("Trust workspace?", substring = true)
        rule.onNodeWithTag("core-detail-ask-option-0").assertDoesNotExist()
        rule.onNodeWithTag("core-detail-ask-blocked-open-terminal").assertIsDisplayed().performClick()
        assertEquals(SessionKey("m-ref", "s-ref"), openedTerminal)
    }
}
