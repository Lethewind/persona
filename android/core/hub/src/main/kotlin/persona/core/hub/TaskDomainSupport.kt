package persona.core.hub

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.booleanOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.Todo
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.CoreTaskPriority
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoCounts
import persona.core.contracts.generated.TodoCountsSections
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoID

/** A page from `GET /api/v1/tasks`; only the scalar fields the shared Android row can safely consume. */
@Serializable
internal data class CoreTaskPageWire(
    val tasks: List<CoreTaskRowWire> = emptyList(),
    val counts: CoreTaskCountsWire? = null,
    @SerialName("next_cursor") val nextCursor: String? = null,
)

/** Core detail and Personal item envelopes kept as objects until their domain-specific decode/merge. */
@Serializable
internal data class DomainItemEnvelope(
    val task: JsonObject? = null,
    val item: JsonObject? = null,
    val todo: JsonObject? = null,
)

@Serializable
internal data class CoreTaskCountsWire(
    val open: Int = 0,
    val closed: Int = 0,
    @SerialName("needs_you") val needsYou: Int = 0,
)

/**
 * The deliberately narrow Core TaskSummary projection. Nested task state is not decoded here: a list response must
 * never replace the rich agents, supervision, asks or checks already known for the same row.
 */
@Serializable
internal data class CoreTaskRowWire(
    val id: String,
    val manager: String? = null,
    val title: String = "",
    val phase: CoreTaskPhase = CoreTaskPhase.Idle,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("done_at") val doneAt: String? = null,
    @SerialName("seen_at") val seenAt: String? = null,
    @SerialName("cancelled_at") val cancelledAt: String? = null,
    @SerialName("due_at") val dueAt: String? = null,
    val project: String? = null,
    val quiet: Boolean = false,
    @SerialName("ask_pending") val askPending: Boolean? = null,
    val priority: CoreTaskPriority? = null,
    @SerialName("direction_id") val directionId: String? = null,
    @SerialName("effective_direction_id") val effectiveDirectionId: String? = null,
)

internal fun CoreTaskRowWire.phaseValue(): TodoPhase = when (phase) {
    CoreTaskPhase.NeedsYou -> TodoPhase.NeedsYou
    CoreTaskPhase.Working -> TodoPhase.Working
    CoreTaskPhase.Waiting -> TodoPhase.Waiting
    CoreTaskPhase.PendingReview -> TodoPhase.Ready
    CoreTaskPhase.Done, CoreTaskPhase.Cancelled -> TodoPhase.Done
    CoreTaskPhase.Idle -> TodoPhase.Todo
    is CoreTaskPhase.Unknown -> TodoPhase.Unknown(phase.raw)
}

internal fun CoreTaskRowWire.sectionValue(previous: Todo?): TodoListSection {
    val phase = phaseValue()
    val wasClosed = previous?.let { it.isDone || it.isCancelled || it.view?.phase == TodoPhase.Done }
    val canWait = previous?.view?.section == TodoListSection.CanWait || previous?.ask?.forBriefing == true
    return when (phase) {
        TodoPhase.NeedsYou -> if (canWait) TodoListSection.CanWait else TodoListSection.NeedsYou
        TodoPhase.Working -> TodoListSection.Working
        TodoPhase.Waiting -> TodoListSection.Waiting
        TodoPhase.Ready -> TodoListSection.JustFinished
        TodoPhase.Done -> when {
            this.phase == CoreTaskPhase.Cancelled || cancelledAt != null || previous?.isCancelled == true && wasClosed == true ->
                TodoListSection.Done
            wasClosed == false -> TodoListSection.JustFinished
            previous?.view?.section == TodoListSection.JustFinished -> TodoListSection.JustFinished
            else -> TodoListSection.Done
        }
        else -> if (previous?.somedayUntil.isNullOrBlank()) TodoListSection.Todo else TodoListSection.Someday
    }
}

/** [detailed]: the detail of [previous] has been read before, at any revision. */
internal fun CoreTaskRowWire.needsBoundedDetail(previous: Todo?, detailed: Boolean = false): Boolean {
    if (askPending == true && previous?.ask == null) return true
    // Undo leaves updated_at alone. Older summaries also omit seen_at, so confirm a disappearing mark
    // against the detail before clearing it, within the existing limit on detail reads.
    if (seenAt == null && previous?.seenAt != null) return true
    if (previous == null || previous.updatedAt == updatedAt) return false
    // A changed rich row can have changed dependencies, images, plan fields or delivery state that TaskSummary does
    // not carry. Refresh a small bounded number below instead of replacing those fields with empty defaults.
    // A working task that changed while its row is still narrow is one an Agent is bound to and nobody has read yet.
    return detailed || phase == CoreTaskPhase.Working || previous.agents.isNotEmpty() || previous.supervision != null ||
        previous.delivery != null || previous.check != null || previous.after.isNotEmpty() || previous.images.isNotEmpty()
}

/** Folds a narrow summary into the richest row already known, retaining every field the summary does not return. */
internal fun CoreTaskRowWire.mergeInto(previous: Todo?, owner: String?): Todo {
    val phase = phaseValue()
    val section = sectionValue(previous)
    val oldView = previous?.view
    val canWait = section == TodoListSection.CanWait
    val view = if (oldView == null) {
        TodoSummary(phase = phase, section = section, canWait = if (canWait) true else null)
    } else {
        oldView.copy(
            phase = phase,
            section = section,
            canWait = if (canWait) true else null,
            asks = if (askPending == false) null else oldView.asks,
        )
    }
    val base = previous ?: Todo(id = id)
    val closed = phase == TodoPhase.Done
    val cancelled = this.phase == CoreTaskPhase.Cancelled || cancelledAt != null
    val staleCancellation = !cancelled && base.doneBy == "cancelled"
    return base.copy(
        id = id,
        title = title,
        createdAt = createdAt ?: base.createdAt,
        updatedAt = updatedAt ?: base.updatedAt,
        doneAt = doneAt,
        seenAt = seenAt ?: base.seenAt,
        cancelledAt = cancelledAt,
        doneBy = if (!closed || staleCancellation) null else base.doneBy,
        doneReason = if (!closed || staleCancellation) null else base.doneReason,
        cancelledReason = if (cancelled) base.cancelledReason else null,
        dueAt = dueAt,
        project = project,
        quiet = quiet,
        priority = priority?.raw?.takeUnless { it.isEmpty() || it == "normal" },
        directionId = base.directionId,
        effectiveDirectionId = effectiveDirectionId,
        manager = owner ?: base.manager,
        itemType = "task",
        ask = if (askPending == false) null else base.ask,
        view = view,
    )
}

/** Decodes one Personal To-do item without applying Core-only nested projections to it. */
internal fun personalTodoFromJson(element: JsonElement, manager: String?): Todo? {
    val obj = element as? JsonObject ?: throw IllegalArgumentException("Personal item is not an object")
    if ((obj["schedule_only"] as? JsonPrimitive)?.booleanOrNull == true) return null
    val decoded = JsonCodec.decodeFromJsonElement(Todo.serializer(), obj)
    val closed = decoded.isDone || decoded.isCancelled
    val someday = !closed && (!decoded.somedayUntil.isNullOrBlank() ||
        decoded.view?.section == TodoListSection.Someday || decoded.view?.phase == TodoPhase.Someday)
    val phase = when {
        closed -> TodoPhase.Done
        someday -> TodoPhase.Someday
        else -> TodoPhase.Todo
    }
    val section = when (phase) {
        TodoPhase.Done -> TodoListSection.Done
        TodoPhase.Someday -> TodoListSection.Someday
        else -> TodoListSection.Todo
    }
    return decoded.copy(
        manager = manager ?: decoded.manager,
        itemType = "personal",
        view = (decoded.view ?: TodoSummary()).copy(phase = phase, section = section),
    )
}

/**
 * Folds the rich Core detail `task` member into a summary row. The detail route omits prerequisite topology, which
 * the list/write layer already knows, so that field is explicitly retained.
 */
internal fun mergeCoreTaskDetail(previous: Todo?, raw: JsonObject, owner: String?): Todo? {
    val fields = if (previous == null) {
        raw.toMutableMap()
    } else {
        JsonCodec.encodeToJsonElement(Todo.serializer(), previous).jsonObject.toMutableMap().apply {
            // Core detail uses a different wait projection, and its omitted lifecycle/v2 scalars are authoritative.
            remove("wait")
            for (key in listOf("done_at", "seen_at", "cancelled_at", "due_at", "project", "priority")) remove(key)
        }
    }
    fields.remove("idle")
    for ((key, value) in raw) {
        if (key == "wait" || key == "idle") continue
        fields[key] = value
    }
    val decoded = try {
        JsonCodec.decodeFromJsonElement(Todo.serializer(), JsonObject(fields))
    } catch (_: Exception) {
        return null
    }
    val summary = try {
        JsonCodec.decodeFromJsonElement(CoreTaskRowWire.serializer(), raw)
    } catch (_: Exception) {
        null
    }
    val merged = summary?.mergeInto(decoded, owner) ?: decoded.copy(
        manager = owner ?: decoded.manager ?: previous?.manager,
        itemType = "task",
    )
    return merged.copy(
        wait = previous?.wait ?: merged.wait,
        after = if (raw.containsKey("after")) decoded.after else previous?.after ?: decoded.after,
        prerequisites = if (raw.containsKey("prerequisites")) decoded.prerequisites
            else previous?.prerequisites ?: decoded.prerequisites,
        // Unlike the list summary, an omitted direction on a detail response means that detail did not carry it.
        effectiveDirectionId = if (raw.containsKey("effective_direction_id")) merged.effectiveDirectionId
            else previous?.effectiveDirectionId ?: decoded.effectiveDirectionId,
    )
}

/**
 * Folds a narrow Core write receipt over the old rich row. The receipt intentionally omits agents, asks, delivery,
 * checks, images, topology and views; decoding it as a fresh Todo would erase state the UI already holds.
 */
internal fun mergeTodoWrite(previous: Todo?, raw: JsonObject, id: String, owner: String?): Todo {
    val base = previous ?: Todo(id = id)
    val fields = JsonCodec.encodeToJsonElement(Todo.serializer(), base).jsonObject.toMutableMap()
    fields.remove("wait")
    fields.remove("idle")
    for (key in listOf("done_at", "seen_at", "cancelled_at", "due_at", "project", "priority")) {
        // TaskWritten uses omitzero/omitempty for these authoritative scalars: absence means cleared, not "keep".
        fields.remove(key)
    }
    for ((key, value) in raw) {
        // Core's closed priority vocabulary uses "normal"; the legacy Todo representation uses null/"" for normal.
        if (key == "priority" && (value as? JsonPrimitive)?.content in setOf("", "normal")) {
            fields.remove(key)
            continue
        }
        // Core wait uses its own closed projection and must not be decoded as the legacy wait shape.
        if (key == "wait" || key == "idle") continue
        fields[key] = value
    }
    val decoded = JsonCodec.decodeFromJsonElement(Todo.serializer(), JsonObject(fields))
    val closed = decoded.doneAt != null || decoded.cancelledAt != null
    val cancelled = decoded.cancelledAt != null
    val staleCancellation = !cancelled && decoded.doneBy == "cancelled"
    return decoded.copy(
        id = id,
        manager = owner ?: decoded.manager ?: previous?.manager,
        itemType = previous?.itemType ?: "task",
        doneBy = if (!closed || staleCancellation) null else decoded.doneBy,
        doneReason = if (!closed || staleCancellation) null else decoded.doneReason,
        cancelledReason = if (cancelled) decoded.cancelledReason else null,
    )
}

@Serializable
internal data class WorkspaceDecisionErrorWire(
    val status: Int? = null,
    val code: String? = null,
    val message: String? = null,
)

@Serializable
internal data class WorkspaceDecisionResultWire(
    @SerialName("task_id") val taskId: String = "",
    val ok: Boolean = false,
    val status: Int? = null,
    val error: WorkspaceDecisionErrorWire? = null,
)

@Serializable
internal data class WorkspaceDecisionBatchWire(
    val results: List<WorkspaceDecisionResultWire> = emptyList(),
    val succeeded: Int = 0,
    val failed: Int = 0,
)

@Serializable
internal data class WorkspaceDecisionItemWire(
    @SerialName("task_id") val taskId: String,
)

@Serializable
internal data class WorkspaceDecisionGroupWire(
    val key: String = "",
    @SerialName("cause_kind") val causeKind: persona.core.contracts.generated.TodoDecisionCauseKind =
        persona.core.contracts.generated.TodoDecisionCauseKind.Unknown(""),
    val label: String = "",
    val url: String? = null,
    val items: List<WorkspaceDecisionItemWire> = emptyList(),
    val count: Int = 0,
)

@Serializable
internal data class WorkspaceDecisionGroupsWire(
    val groups: List<WorkspaceDecisionGroupWire> = emptyList(),
    @SerialName("total_pending") val totalPending: Int = 0,
)

internal fun WorkspaceDecisionGroupsWire.toLegacyGroups() =
    persona.core.contracts.generated.TodoDecisionGroupsResponse(
        groups = groups.map { group ->
            persona.core.contracts.generated.TodoDecisionGroup(
                key = group.key,
                causeKind = group.causeKind,
                label = group.label,
                url = group.url,
                todoIds = group.items.map { TodoID(it.taskId) },
                count = group.count,
            )
        },
        totalPending = totalPending,
    )

/** Counts the rows actually returned by both domains; Core-only counts omit Personal and mishandle Can wait/quiet. */
internal fun List<Todo>.dualDomainCounts(): TodoCounts {
    val byId = associateBy { it.id }
    var needsYou = 0
    var needsYouRows = 0
    var working = 0
    var waiting = 0
    var todo = 0
    var justFinished = 0
    var someday = 0
    var done = 0
    var canWait = 0
    var open = 0
    for (row in this) {
        val parent = row.partOf?.takeIf { it.isNotBlank() && it != row.id }?.let(byId::get)
        val parentOpen = parent != null && !parent.isDone && !parent.isCancelled &&
            parent.view?.phase != TodoPhase.Done
        if (parentOpen && !row.id.startsWith("todo_od_")) continue
        val closed = row.isDone || row.isCancelled || row.view?.phase == TodoPhase.Done
        val section = if (closed && row.view?.section != TodoListSection.JustFinished) {
            TodoListSection.Done
        } else if (!closed && !row.somedayUntil.isNullOrBlank()) {
            TodoListSection.Someday
        } else {
            row.view?.section ?: if (closed) TodoListSection.Done else TodoListSection.Todo
        }
        if (!closed && section != TodoListSection.Someday) open++
        if (section == TodoListSection.NeedsYou) {
            needsYouRows++
            if (!row.quiet) needsYou++
        }
        if (section == TodoListSection.Working || section == TodoListSection.Waiting) {
            if (section == TodoListSection.Working) working++ else waiting++
        }
        when (section) {
            TodoListSection.NeedsYou -> Unit
            TodoListSection.CanWait -> canWait++
            TodoListSection.Working -> Unit
            TodoListSection.Waiting -> Unit
            TodoListSection.Todo -> todo++
            TodoListSection.JustFinished -> justFinished++
            TodoListSection.Someday -> someday++
            TodoListSection.Done -> done++
            is TodoListSection.Unknown -> Unit
        }
    }
    return TodoCounts(
        open = open,
        needsYou = needsYou,
        inProgress = working + waiting,
        sections = TodoCountsSections(
            needsYou = needsYouRows,
            canWait = canWait,
            working = working,
            waiting = waiting,
            todo = todo,
            justFinished = justFinished,
            someday = someday,
            done = done,
        ),
    )
}

/** Adds due buckets from several managers without letting the last manager replace the others. */
internal fun mergeTodoDue(first: TodoBoardDue?, second: TodoBoardDue?): TodoBoardDue? {
    if (first == null) return second
    if (second == null) return first
    val byKey = LinkedHashMap<String, TodoBoardDueGroup>()
    for (group in first.groups + second.groups) {
        val key = group.key.raw
        val old = byKey[key]
        byKey[key] = if (old == null) {
            group
        } else {
            old.copy(
                totalCount = old.totalCount + group.totalCount,
                visibleCount = old.visibleCount + group.visibleCount,
                todoIds = (old.todoIds + group.todoIds).distinctBy { it.raw },
            )
        }
    }
    val firstBoundary = first.nextBoundary?.takeIf(String::isNotBlank)
    val secondBoundary = second.nextBoundary?.takeIf(String::isNotBlank)
    val knownOrder = TodoBoardDueKey.ALL.map { it.raw }.toSet()
    val orderedKeys = TodoBoardDueKey.ALL.map { it.raw }.filter { it in byKey } +
        byKey.keys.filter { it !in knownOrder }
    val nextBoundary = when {
        firstBoundary == null -> secondBoundary
        secondBoundary == null -> firstBoundary
        else -> {
            val firstInstant = runCatching { java.time.Instant.parse(firstBoundary) }.getOrNull()
            val secondInstant = runCatching { java.time.Instant.parse(secondBoundary) }.getOrNull()
            when {
                firstInstant != null && secondInstant != null ->
                    if (firstInstant <= secondInstant) firstBoundary else secondBoundary
                firstInstant != null -> firstBoundary
                secondInstant != null -> secondBoundary
                else -> minOf(firstBoundary, secondBoundary)
            }
        }
    }
    return TodoBoardDue(
        groups = orderedKeys.map { key -> byKey.getValue(key) },
        nextBoundary = nextBoundary,
        zone = first.zone ?: second.zone,
    )
}
