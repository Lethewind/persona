package persona.core.contracts.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import persona.core.contracts.DecisionReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDelivery
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskExternalRun
import persona.core.contracts.generated.TaskList
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskPageCursor
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TodoAskAnswer
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoBlockerID
import persona.core.contracts.generated.TodoStillRunning

/** A task ID is unique within its owning manager. */
data class TaskAddress(val manager: TaskManagerID, val id: TaskID) {
    constructor(row: TaskSummary) : this(row.manager, row.id)
}

enum class CoreTasksAccess(val canRead: Boolean, val canWrite: Boolean) {
    Unavailable(false, false),
    Offline(false, false),
    ReadOnly(true, false),
    ReadWrite(true, true),
}

/** Resolve the selected assistant's switch and its live roster entry together. */
fun AssistantSnapshot.coreTasksAccess(roster: ManagerRoster?): CoreTasksAccess {
    if (!tasksKernelEnabled) return CoreTasksAccess.Unavailable
    val entry = roster?.manager(managerId) ?: return CoreTasksAccess.Unavailable
    if (!entry.online) return CoreTasksAccess.Offline
    if (entry.tasksContractsV1 != true) return CoreTasksAccess.Unavailable
    return if (entry.tasksWriteRoutesV1 == true) CoreTasksAccess.ReadWrite else CoreTasksAccess.ReadOnly
}

/** A missing search announcement cannot be inferred from the other task capabilities. */
val HubManager.canSearchCoreTasks: Boolean
    get() = online && tasksContractsV1 == true && tasksSearchV1 == true

enum class CoreTaskFilter(val wire: String) {
    All(""),
    Active("active"),
    NeedsYou("needs_you"),
    Closed("closed"),
}

data class CoreTaskQuery(
    val filter: CoreTaskFilter = CoreTaskFilter.All,
    val search: String? = null,
    val limit: Int? = null,
)

/** The manager's full snapshot validator, distinct from the ETag of one page. */
@JvmInline
value class TaskRevision(val raw: String)

data class CoreTaskValidators(val etag: String?, val revision: TaskRevision?)

sealed interface ConditionalTaskRead<out T> {
    val validators: CoreTaskValidators

    data class Updated<T>(val value: T, override val validators: CoreTaskValidators) : ConditionalTaskRead<T>
    data class NotModified(override val validators: CoreTaskValidators) : ConditionalTaskRead<Nothing>
}

/** The single-manager Core Tasks routes. The legacy task feed and /todos have their own [TasksApi]. */
interface CoreTasksApi {
    suspend fun list(
        manager: TaskManagerID,
        query: CoreTaskQuery = CoreTaskQuery(),
        cursor: TaskPageCursor? = null,
        ifNoneMatch: String? = null,
    ): ConditionalTaskRead<TaskList>

    suspend fun revision(manager: TaskManagerID, ifNoneMatch: TaskRevision? = null): ConditionalTaskRead<TaskRevision>
    suspend fun detail(address: TaskAddress): CoreTaskDetail
    suspend fun timeline(address: TaskAddress): CoreTaskTimeline
    suspend fun image(address: TaskAddress, imageId: String): ByteArray

    /** Reuse [operationId] if retrying the same create after losing its response. */
    suspend fun create(manager: TaskManagerID, input: CoreTaskCreate, operationId: String): CoreTaskWrite
    suspend fun patch(address: TaskAddress, input: CoreTaskPatch): CoreTaskWrite
    suspend fun delete(address: TaskAddress)
    suspend fun setSeen(address: TaskAddress, seen: Boolean): CoreTaskWrite
    suspend fun setQuiet(address: TaskAddress, quiet: Boolean): CoreTaskWrite
    suspend fun accept(address: TaskAddress, input: CoreTaskAccept): CoreTaskAcceptance
    suspend fun doneCheck(address: TaskAddress, apply: Boolean = false): CoreTaskDoneCheck
    /** The retry route still returns the shared to-do action envelope. */
    suspend fun retry(address: TaskAddress, input: CoreTaskRetry = CoreTaskRetry()): Todo

    suspend fun blockers(address: TaskAddress): List<CoreTaskGate>
    suspend fun addBlocker(address: TaskAddress, blocker: CoreTaskBlocker): CoreTaskGate
    suspend fun satisfyBlocker(address: TaskAddress, blockerId: TodoBlockerID)
    suspend fun removeBlocker(address: TaskAddress, blockerId: TodoBlockerID)

    /** Reuse [operationId] (bare UUID) if retrying the same ask answer after losing its response. */
    suspend fun answerAsk(
        address: TaskAddress,
        askId: String,
        input: TodoAskAnswer,
        operationId: String,
    ): TodoAskAnswered = throw UnsupportedOperationException("answerAsk is not supported")

    suspend fun recordDecision(address: TaskAddress, input: CoreTaskDecisionInput): CoreTaskDecisionWrite =
        throw UnsupportedOperationException("recordDecision is not supported")

    suspend fun editDecisionSupersedes(address: TaskAddress, decisionId: String, supersedesId: String): TodoDecision =
        throw UnsupportedOperationException("editDecisionSupersedes is not supported")

    suspend fun addLink(address: TaskAddress, input: CoreTaskLinkInput): CoreTaskLink =
        throw UnsupportedOperationException("addLink is not supported")

    suspend fun removeLink(address: TaskAddress, linkId: String): Unit =
        throw UnsupportedOperationException("removeLink is not supported")

    suspend fun dismissDecision(address: TaskAddress, reviewAt: String): DecisionReview =
        throw UnsupportedOperationException("dismissDecision is not supported")

    suspend fun undoDismissDecision(address: TaskAddress, reviewAt: String, dismissalId: String): DecisionReview =
        throw UnsupportedOperationException("undoDismissDecision is not supported")

    /** Start or replay an owner-approved continuation handoff (`POST /api/v1/tasks/{id}/handoffs`). */
    suspend fun handoff(address: TaskAddress, input: CoreTaskHandoffInput): TodoContextHandoff =
        throw UnsupportedOperationException("handoff is not supported")

    /** Bind an existing Agent session to a Core Task (`PUT /api/v1/tasks/{id}/agents/{mid}/{sid}`). */
    suspend fun bindAgent(address: TaskAddress, machineId: String, sessionId: String): Unit =
        throw UnsupportedOperationException("bindAgent is not supported")

    /** Unbind a linked Agent session from a Core Task (`DELETE /api/v1/tasks/{id}/agents/{mid}/{sid}`). */
    suspend fun unbindAgent(address: TaskAddress, machineId: String, sessionId: String): Unit =
        throw UnsupportedOperationException("unbindAgent is not supported")
}

@Serializable
data class CoreTaskCreate(val title: String, val notes: String? = null, val images: List<TodoImageUpload> = emptyList())

@Serializable
data class CoreTaskPatch(val title: String? = null, val notes: String? = null, val done: Boolean? = null)

@Serializable
data class CoreTaskWritten(
    val id: TaskID,
    val manager: TaskManagerID,
    val title: TaskTitle,
    val notes: String,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
    @SerialName("done_at") val doneAt: String? = null,
    @SerialName("reopened_at") val reopenedAt: String? = null,
    @SerialName("seen_at") val seenAt: String? = null,
    val quiet: Boolean,
    @SerialName("external_run") val externalRun: TaskExternalRun? = null,
) {
    val address: TaskAddress get() = TaskAddress(manager, id)
}

@Serializable
data class CoreTaskWrite(
    val task: CoreTaskWritten,
    @SerialName("still_running") val stillRunning: TodoStillRunning? = null,
)

@Serializable
data class CoreTaskAccept(
    @SerialName("asked_at") val askedAt: String,
    val option: String? = null,
    val response: Response? = null,
    val answers: Map<String, String>? = null,
    @SerialName("execution_mode") val executionMode: String? = null,
    @SerialName("execution_revision") val executionRevision: String? = null,
) {
    @Serializable
    enum class Response {
        @SerialName("decide_yourself") DecideYourself,
        @SerialName("not_what_i_asked") NotWhatIAsked,
        @SerialName("explain_first") ExplainFirst,
    }
}

@Serializable
data class CoreTaskAcceptance(
    val ok: Boolean = true,
    @SerialName("delivered") private val deliveredWire: String? = null,
    @SerialName("delivery_ref") val deliveryRef: String? = null,
    val reason: String? = null,
    @SerialName("still_running") val stillRunning: TodoStillRunning? = null,
) {
    enum class Delivery { None, Pending, Unknown }

    val delivered: Delivery? get() = when (deliveredWire) {
        null -> null
        "none" -> Delivery.None
        "pending" -> Delivery.Pending
        else -> Delivery.Unknown
    }

    /** Maps this acceptance payload's wire delivery field to the shared [TaskAnswerDelivery] contract. */
    fun toTaskAnswerDelivery(): TaskAnswerDelivery = TaskAnswerDelivery.fromWire(deliveredWire)
}

@Serializable
data class CoreTaskRetry(val launcher: String? = null, val model: String? = null)

@Serializable
data class CoreTaskDoneCheck(
    val verdict: Verdict = Verdict.Unknown,
    val reason: String,
    @SerialName("would_close") val wouldClose: Boolean,
    val skip: String,
    val replies: Int,
    val delivery: TodoDelivery? = null,
    val applied: Boolean? = null,
    val stage: String? = null,
) {
    @Serializable
    enum class Verdict {
        @SerialName("done") Done,
        @SerialName("not_done") NotDone,
        @SerialName("waiting") Waiting,
        @SerialName("needs_user") NeedsUser,
        @SerialName("unsure") Unsure,
        @SerialName("undelivered") Undelivered,
        Unknown,
    }
}

@Serializable
data class CoreTaskDecisionInput(
    val question: String,
    val choice: String,
    val reason: String? = null,
    @SerialName("supersedes_id") val supersedesId: String? = null,
    val source: String? = null,
)

@Serializable
data class CoreTaskDecisionWrite(
    val decision: TodoDecision,
    val inserted: Boolean = true,
)

@Serializable
enum class CoreTaskLinkRole(val wire: String) {
    @SerialName("delivery") Delivery("delivery"),
    @SerialName("reference") Reference("reference"),
    @SerialName("context") Context("context"),
}

@Serializable
data class CoreTaskLinkInput(
    val kind: String,
    @SerialName("external_ref") val externalRef: String,
    val role: CoreTaskLinkRole = CoreTaskLinkRole.Reference,
    val label: String? = null,
    val url: String? = null,
)

/** Wire payload for `POST /api/v1/tasks/{id}/handoffs`, strictly matching `todoHandoffPostRequest`. */
@Serializable
data class CoreTaskHandoffInput(
    @SerialName("operation_id") val operationId: String,
    val machine: String? = null,
    val launcher: String? = null,
    val tier: String? = null,
    val model: String? = null,
    val effort: String? = null,
    val speed: String? = null,
    val prompt: String? = null,
    val permission: String? = null,
    val preview: Boolean = false,
    val rerun: Boolean = false,
    val regenerate: Boolean = false,
    @SerialName("defer_on_missing_sources") val deferOnMissingSources: Boolean = false,
)
