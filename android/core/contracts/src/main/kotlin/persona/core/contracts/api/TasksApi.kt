package persona.core.contracts.api

import java.io.IOException
import persona.core.contracts.FeedItem
import persona.core.contracts.LnModeResponse
import persona.core.contracts.PushInterceptsResponse
import persona.core.contracts.FeedResponse
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoCounts
import persona.core.contracts.generated.TodoSharedBlocker

/** A confirmed card-scoped dismissal, retaining the token required for a lightweight Undo. */
data class MessageDraftDismissal(val item: FeedItem, val dismissalId: String)

/** [TasksApi.sessionChanges]: the revision to follow next, and every session added, changed or removed before it. */
data class SessionChanges(val revision: String, val touched: Set<persona.core.contracts.SessionKey>)

/** A task-private report's exact response bytes and declared Content-Type. */
data class TodoReportContent(val bytes: ByteArray, val mime: String)

/** The bounded native reader refuses a response before it can exhaust the app's memory. */
class TodoReportTooLargeException : IOException("Todo report is too large")

/** One bounded feed range, with its request owner captured before the first page. */
fun interface FeedPageReader {
    suspend fun read(since: String?, cursor: String?): FeedResponse
}

/** The default To-dos window and the Hub's projections for the complete list. */
data class TodoListSnapshot(
    val todos: List<Todo>,
    val counts: TodoCounts? = null,
    val sharedBlockers: List<TodoSharedBlocker> = emptyList(),
    val closedCursors: List<TodoHistoryCursor> = emptyList(),
    /** Monotonic to-do write high-water mark; null from an older or mixed-manager hub. */
    val todoWriteSeq: Long? = null,
    /** Server-owned v2 board projection carried on `GET /api/v1/todos`; null on older hubs. */
    val board: TodoBoardProjection? = null,
    /** Per-manager v2 board projections on multi-manager hubs; null on single-manager or older hubs. */
    val boardsByManager: Map<String, TodoBoardProjection>? = null,
)

/** An opaque continuation belongs to the manager whose list supplied it. */
data class TodoHistoryCursor(val manager: String?, val cursor: String)

/** A page can contain open rows that already appeared in the default window. */
data class TodoHistoryPage(val todos: List<Todo>, val nextCursor: String? = null)

/** The capability disappeared before a launcher-specific Retry; never turn it into a plain Retry. */
class LauncherRetryUnsupportedException : UnsupportedOperationException("Launcher retry unavailable")

/** The connected hub does not expose the parked-watch control routes (`watch/check`, `watch/stop`). */
class TaskWatchUnsupportedException : UnsupportedOperationException("Task watch controls unavailable")

/** Tasks dispatched from an assistant conversation (docs/assistant/unified-entry.md; docs/protocol/protocol.md "Tasks and the chat feed"). */
interface TasksApi {
    /** Low-distraction mode as reported by the hub; null when there is no answer. */
    suspend fun lnMode(): LnModeResponse? = null
    suspend fun pushIntercepts(): PushInterceptsResponse = PushInterceptsResponse(emptyList())
    /** Exact metadata for a bound agent, independent of the Agents list filter and page. */
    suspend fun taskAgent(key: persona.core.contracts.SessionKey): persona.core.contracts.Session? = null
    /**
     * The sessions changed or gone after [since], a revision an earlier answer gave; with no [since], only the current
     * revision. Bound agents follow `sessions_list` hints with this one changes-only read, re-reading exactly only the
     * agents it names. Null when the hub has no bounded session list: each agent is then read again on every hint.
     * Throws [SessionListExpired] when the hub no longer keeps [since].
     */
    suspend fun sessionChanges(since: String?): SessionChanges? = null
    suspend fun todos(): List<Todo>
    suspend fun todoList(): TodoListSnapshot = TodoListSnapshot(todos())
    suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage = TodoHistoryPage(emptyList())
    /** A single to-do, including one beyond the default list window. */
    suspend fun todo(id: String): Todo? = null
    suspend fun todoHandoffs(id: String): List<TodoContextHandoff> = emptyList()
    suspend fun requestTodoHandoff(id: String, request: TodoHandoffRequest): TodoContextHandoff =
        throw UnsupportedOperationException("To-do handoffs unavailable")
    /** A new to-do (`POST /api/v1/todos`), due at [due] when given (`due_at` or `due_date`: the calendar's tap, #4200). */
    suspend fun createTodo(title: String, notes: String = "", due: persona.core.contracts.TodoDue? = null): Todo = error("createTodo not implemented")
    /** A new to-do with optional bound repositories (`repository_bindings`). */
    suspend fun createTodo(
        title: String,
        notes: String = "",
        due: persona.core.contracts.TodoDue? = null,
        repositoryBindings: CreateRepositoryBindings? = null,
    ): Todo = createTodo(title, notes, due)
    /**
     * Creates a new to-do with optional private images (`POST /api/v1/todos`, #11084), carrying [operationId] in
     * `X-Persona-Op-Id` when [images] is non-empty and verifying persisted image metadata on the response.
     */
    suspend fun createTodoWithImages(
        title: String,
        notes: String = "",
        due: persona.core.contracts.TodoDue? = null,
        images: List<persona.core.contracts.TodoImageUpload> = emptyList(),
        operationId: String? = null,
    ): Todo = if (images.isEmpty()) createTodo(title, notes, due) else throw persona.core.contracts.TodoImagesUnsupportedException()
    /** Reads one private to-do image's exact bytes (`GET /api/v1/todos/{id}/images/{image}`, #11084) under [manager]. */
    suspend fun todoImageBytes(todoId: String, imageId: String, manager: String? = null): ByteArray =
        throw persona.core.contracts.TodoImagesUnsupportedException()
    /** Reads a task-private Markdown/text report. Null [manager] sends no ambient manager scope. */
    suspend fun todoReport(todoId: String, reportId: String, manager: String? = null): TodoReportContent =
        throw UnsupportedOperationException("Task reports unavailable")
    /**
     * Reads on-demand causal audit events for a to-do (`GET /api/v1/todos/{id}/trace`, #16433) under [manager].
     * Returns null when the hub does not expose the trace route (older hub 404) or when `todos_v2` is disabled (409).
     */
    suspend fun todoCausalTrace(todoId: String, manager: String? = null): persona.core.contracts.TodoCausalTraceResponse? = null
    /**
     * Reads the server-owned v2 to-do board projection (`GET /api/v1/todos?closed_limit=50`, #18465).
     * Returns null on older hubs, when `todos_v2` is disabled, or when the route is unavailable.
     */
    suspend fun todoBoard(manager: String? = null): persona.core.contracts.generated.TodoBoardRead? = null
    suspend fun patchTodo(id: String, title: String? = null, notes: String? = null, done: Boolean? = null): Todo = error("patchTodo not implemented")
    /** Files a Just finished to-do under Done, or removes only that seen mark for Undo (`PUT` / `DELETE …/{id}/seen`). */
    suspend fun setTodoSeen(id: String, seen: Boolean): Todo = error("setTodoSeen not implemented")
    /** Moves a to-do's due date (`PATCH /api/v1/todos/{id}` with `due_at` or `due_date`, the other cleared; #2045). */
    suspend fun setTodoDue(id: String, due: persona.core.contracts.TodoDue): Todo = error("setTodoDue not implemented")
    /** Clears a to-do's due date (`PATCH /api/v1/todos/{id}` with `{"due_at": null}`), leaving reminder and priority intact. */
    suspend fun clearTodoDue(id: String): Todo = error("clearTodoDue not implemented")
    /** Updates a to-do's priority (`PATCH /api/v1/todos/{id}` with `{"priority": "high" | "" | "low"}`). */
    suspend fun setTodoPriority(id: String, priority: String): Todo = error("setTodoPriority not implemented")
    /** The detail page's due date, reminder and priority, all three in one PATCH (#4636). */
    suspend fun setTodoPlan(id: String, plan: persona.core.contracts.TodoPlan): Todo = error("setTodoPlan not implemented")
    /** Replaces a to-do's prerequisite ids (`PATCH /api/v1/todos/{id}` with `{"after": [...]}`; #26743 / #26774). */
    suspend fun setTodoAfter(id: String, after: List<String>): Todo = error("setTodoAfter not implemented")
    suspend fun deleteTodo(id: String) = Unit
    suspend fun linkTodoAgent(todoId: String, machineId: String, sessionId: String) = Unit
    suspend fun unlinkTodoAgent(todoId: String, machineId: String, sessionId: String) = Unit
    /** "Attach to to-do" a whole project (PUT /api/v1/todos/{id}/spaces/{mid}/{space}): its agents follow the todo. */
    suspend fun linkTodoSpace(todoId: String, machineId: String, space: String): Unit = error("linkTodoSpace not implemented")
    /** "Remove from to-do": the project and the agents it brought leave the todo. */
    suspend fun unlinkTodoSpace(todoId: String, machineId: String, space: String): Unit = error("unlinkTodoSpace not implemented")
    /** A to-do's decisions (#1618), oldest first, the revised ones included (`GET /api/v1/todos/{id}/decisions?all=1`). */
    suspend fun todoDecisions(todoId: String): List<persona.core.contracts.TodoDecision> = error("todoDecisions not implemented")
    /** Records a decision by hand; with [supersedesId], one that revises that earlier decision. A blank reason is not sent. */
    suspend fun addTodoDecision(todoId: String, question: String, choice: String, reason: String = "", supersedesId: String = ""):
        persona.core.contracts.TodoDecision = error("addTodoDecision not implemented")
    /** Submits explicit options or custom replies for multiple pending decisions (`POST /api/v1/todos/decisions/batch`). */
    suspend fun submitTodoDecisionsBatch(items: List<persona.core.contracts.TodoDecisionBatchItem>):
        persona.core.contracts.TodoDecisionBatchResponse = error("submitTodoDecisionsBatch not implemented")
    /** Server-computed same-cause clusters of pending decisions (`GET /api/v1/todos/decisions/groups`); null when unsupported or disabled. */
    suspend fun todoDecisionGroups(): persona.core.contracts.generated.TodoDecisionGroupsResponse? = null
    /** Bound repositories and Issue/PR links (`GET /api/v1/todos/{id}/repositories`); null when an older hub lacks the route. */
    suspend fun todoRepositories(todoId: String): TaskRepositorySet? = null
    /** Replaces bound repositories and links using dual CAS (`PUT /api/v1/todos/{id}/repositories`). */
    suspend fun setTodoRepositories(
        todoId: String,
        expectedRevision: Long,
        expectedCatalogRevision: Long,
        repositories: List<TaskRepositoryInput>,
    ): TaskRepositorySet = throw UnsupportedOperationException("Todo repositories unavailable")
    /** Replaces Issue/PR links on one bound repository (`PUT /api/v1/todos/{id}/repositories/{repoId}/links`). */
    suspend fun setTodoRepositoryLinks(
        todoId: String,
        repoId: String,
        expectedRevision: Long,
        links: List<RepositoryLinkInput>,
    ): TaskRepositorySet = throw UnsupportedOperationException("Todo repository links unavailable")
    /** Repository catalog for the request's manager (`GET /api/v1/assistant/repositories`); null on older hubs. */
    suspend fun assistantRepositories(): RepositoryCatalog? = null

    /** A conversation's feed after [since] (an ISO time; null: all of it), with the plans its `plan` items name. */
    suspend fun feed(conversation: String, since: String?): FeedResponse
    /** Paginated reads retain the original since and owner; transports without cursors keep their existing read. */
    fun feedPages(conversation: String): FeedPageReader = FeedPageReader { since, _ -> feed(conversation, since) }
    suspend fun startPlan(id: String, remember: Boolean): TaskPlan
    /** "Start" after "Edit": [tasks] replaces the plan's tasks by index with what the user changed (null: as planned). */
    suspend fun startPlan(id: String, remember: Boolean, tasks: List<persona.core.contracts.PlanTask>?): TaskPlan = startPlan(id, remember)
    /** Previews resolved per-task execution permissions before starting a plan or resuming deferred tasks. */
    suspend fun previewPlanPermissions(
        id: String,
        tasks: List<persona.core.contracts.PlanTask>? = null,
    ): persona.core.contracts.generated.PlanPermissionReview =
        throw UnsupportedOperationException("Plan permission preview unavailable")
    /** Starts a plan (or resumes deferred tasks) with a confirmed permission snapshot. */
    suspend fun startPlanWithPermissions(
        id: String,
        remember: Boolean,
        tasks: List<persona.core.contracts.PlanTask>? = null,
        permissions: List<persona.core.contracts.generated.TaskPermissionPreview> = emptyList(),
        startReadyOnly: Boolean = false,
    ): TaskPlan = if (tasks == null) startPlan(id, remember) else startPlan(id, remember, tasks)
    suspend fun dismissPlan(id: String): TaskPlan
    /**
     * "Retry" on a task whose agent did not start (#1396): the hub starts the same task again in the same todo and answers
     * it reopened, without its error. Refused (409) when the machine is offline or the task did not fail to start.
     */
    suspend fun retryTask(todoId: String): Todo
    /** Retry on the first suggested launcher (feature `task_retry_launcher`); never silently falls back to plain Retry. */
    suspend fun retryTaskOnLauncher(todoId: String, launcher: String): Todo =
        throw LauncherRetryUnsupportedException()
    /** Answer a failed start's terminal question (feature `todo_start_answer`), returning the reopened to-do. */
    suspend fun answerTaskStart(todoId: String, choice: String): Todo =
        throw UnsupportedOperationException("Task start answers unavailable")
    /** Request an immediate check for the displayed parked watch round (`POST /api/v1/todos/{id}/watch/check`). */
    suspend fun checkTaskWatch(todoId: String, parkAt: String): Unit =
        throw TaskWatchUnsupportedException()
    /** Stop periodic checks for the displayed parked watch round (`POST /api/v1/todos/{id}/watch/stop`). */
    suspend fun stopTaskWatch(todoId: String, parkAt: String): Unit =
        throw TaskWatchUnsupportedException()
    /** Removes a task: its todo goes; its agents and their chats stay. */
    suspend fun removeTask(todoId: String)
    /** Accept only the owner's displayed round, never a newer ask under the same todo id. */
    suspend fun acceptTask(todoId: String, askedAt: String): Unit = error("Task acceptance unavailable")
    /**
     * Same accept route as [acceptTask] (`POST /api/v1/todos/{id}/accept`), preserving `delivered`
     * (`202` `delivered: "pending"` with `delivery_ref`, or `200` `delivered: "none"`).
     * Defaults to calling [acceptTask] and reporting [TaskAnswerDelivery.Delivered] so existing fakes stay compatible.
     */
    suspend fun acceptTaskWithDelivery(todoId: String, askedAt: String): TaskAnswerOutcome {
        acceptTask(todoId, askedAt)
        return TaskAnswerOutcome(TaskAnswerDelivery.Delivered)
    }
    /** Accept displayed plain verification rounds in the main conversation (`POST /api/v1/todos/accept-verifications`). */
    suspend fun acceptVerifications(
        conversation: String,
        items: List<AcceptVerificationItem>,
    ): AcceptVerificationsResponse = throw AcceptVerificationsUnsupportedException()
    /**
     * Answer a decision's round through the same accept route (#3804, docs/assistant/todos.md "Decisions the owner can
     * answer"): one of its options, or a fixed answer that says the owner cannot answer it as asked.
     */
    suspend fun answerTask(todoId: String, askedAt: String, answer: AskAnswer): Unit = error("Task answers unavailable")
    /**
     * Same accept route as [answerTask], returning the delivery state (`delivered`: absent/`"yes"`, `"pending"`, or `"none"`).
     * Defaults to calling [answerTask] and reporting [TaskAnswerDelivery.Delivered] so existing fakes stay compatible.
     */
    suspend fun answerTaskWithDelivery(todoId: String, askedAt: String, answer: AskAnswer): TaskAnswerDelivery {
        answerTask(todoId, askedAt, answer)
        return TaskAnswerDelivery.Delivered
    }
    /**
     * Same accept route as [answerTaskWithDelivery], also returning the optional `delivery_ref` carried on
     * `202 delivered: "pending"` responses.
     */
    suspend fun answerTaskWithOutcome(todoId: String, askedAt: String, answer: AskAnswer): TaskAnswerOutcome =
        TaskAnswerOutcome(answerTaskWithDelivery(todoId, askedAt, answer))
    /**
     * Answer one of a to-do's own asks (`POST /api/v1/todos/{id}/asks/{ask}/answer`, #10465 / #25534), including
     * `outcome: "decline"` on a blocked round (`200 answered`, `delivered: "none"`) and resending `chosen`.
     */
    suspend fun answerAsk(
        todoId: String,
        askId: String,
        answer: persona.core.contracts.generated.TodoAskAnswer,
        operationId: String? = null,
    ): persona.core.contracts.generated.TodoAskAnswered =
        throw UnsupportedOperationException("Task ask answers unavailable")
    /** Mark a question left for a briefing as handled (`POST /api/v1/later/{id}/handled`). */
    suspend fun markLaterHandled(questionId: String): Unit = error("Later-question handling unavailable")
    /**
     * "Always" on a card's suggested rule (#4929, `POST /api/v1/assistant/rule-suggestions/{id}/always`): the hub counts
     * the answers again and makes the rule only if they still earn it. 404: not earned any more, or already answered.
     */
    suspend fun ruleAlways(suggestionId: String): persona.core.contracts.RuleSuggestionMade = error("Rule suggestions unavailable")
    /** "Not now": the line is not shown for its kind and scope for 30 days (`…/rule-suggestions/{id}/not-now`). */
    suspend fun ruleNotNow(suggestionId: String): Unit = error("Rule suggestions unavailable")
    /** Sends text straight to a task's agent; the answer is the conversation's new `routed` item. */
    suspend fun route(conversation: String, todoId: String, text: String): FeedItem
    /**
     * Sends text to a task's Agent on `POST /api/v1/assistant/conversations/{id}/route`, optionally targeting a
     * decision round via [askedAt] and tracking `X-Persona-Op-Id` via [operationId] (#10465 / #25289).
     * Parses `delivered` (`"pending"` / `"none"` / absent) and optional `delivery_ref` without dropping `recorded: true`
     * on `409` refusals. Defaults to [route] with [TaskAnswerDelivery.Delivered] for backward compatibility with fakes.
     */
    suspend fun routeWithDelivery(
        conversation: String,
        todoId: String,
        text: String,
        askedAt: String? = null,
        operationId: String? = null,
    ): RoutedAnswerResult = RoutedAnswerResult(route(conversation, todoId, text))
    /** The conversation's "Today" card for the user's day (made on the first call of the day). */
    suspend fun today(conversation: String): FeedItem
    /** The main assistant conversation's id (GET /api/v1/assistant `main`), null when there is none. */
    suspend fun mainConversation(): String?
    /**
     * "Send" on a message card: the draft goes out through the inbox, which files the item as done and records it on
     * the card ([card], the card's id: sent once per card however many taps or devices).
     */
    suspend fun inboxReply(itemId: String, text: String, card: String? = null)

    /** Retain the authoritative live event owner before a card can be acted on, including the unstamped built-in manager. */
    fun noteFeedOwner(item: FeedItem, manager: String?) = Unit
    /** Dismiss only the displayed message card, checking its exact original draft on the hub. */
    suspend fun dismissMessage(cardId: String, draft: String): MessageDraftDismissal = error("Draft dismissal unavailable")
    /** Undo only this dismissal; the hub rejects a sent, filed or superseded draft. */
    suspend fun undoDismissMessage(cardId: String, dismissalId: String): FeedItem = error("Draft dismissal undo unavailable")

    /**
     * The features the hub these requests go to said in its last hello (`assistant_views`, `assistant_html_bridge`);
     * null when this API cannot tell, which counts as none: a card answers only on a hub that says it can.
     */
    val features: kotlinx.coroutines.flow.StateFlow<Set<String>>? get() = null

    /** A card's action (docs/assistant/assistant-views.md "Persistent submission"): [key] is the card's, sent as one escaped path segment. */
    suspend fun viewAction(conversation: String, key: String, input: persona.core.contracts.generated.ExtensionViewActionInput): AssistantViewAnswer =
        error("viewAction not implemented")

    /** What an assistant's HTML page asked for through its bridge, after the user confirmed it. */
    suspend fun viewHtmlAction(conversation: String, key: String, input: persona.core.contracts.generated.ExtensionAssistantHTMLActionInput): AssistantViewAnswer =
        error("viewHtmlAction not implemented")

    /** Hot-swaps the active role of a running role-orchestration pipeline (`POST /api/v1/tasks/{id}/pipeline/hot-swap`). */
    suspend fun hotSwapRolePipeline(todoId: String, manager: String?, role: String, reason: String? = null) = Unit
}

/** An owner's answer to a decision (`POST /api/v1/todos/{id}/accept`): an option by its label, or a fixed response. */
sealed interface AskAnswer {
    data class Option(
        val label: String,
        val executionMode: String? = null,
        val executionRevision: String? = null,
    ) : AskAnswer

    /** [code]: `decide_yourself`, `not_what_i_asked` or `explain_first`. */
    data class Response(val code: String) : AskAnswer
}

/** Delivery settlement carried on a `200`/`202` decision answer response (`delivered` field, #25289 / #25534). */
enum class TaskAnswerDelivery {
    /** Reached the Agent (or nothing needed to be delivered). */
    Delivered,
    /** Recorded before delivery and still on its way to the Agent (`delivered: "pending"`). */
    Pending,
    /** Recorded and handed to the supervisor because no Agent could take it (`delivered: "none"`). */
    RecordedForSupervisor,
    /** Recorded on the hub, but delivery to the Agent was refused or settled as `failed` (`todo_send_state`). */
    RecordedRefused,
    ;

    companion object {
        fun fromWire(delivered: String?): TaskAnswerDelivery = when (delivered) {
            "pending" -> Pending
            "none" -> RecordedForSupervisor
            else -> Delivered
        }
    }
}
