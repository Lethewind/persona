package persona.core.domain.tasks

import java.time.Instant
import java.time.ZoneId
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TODO_VIEW_FEATURE
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.TodoLine
import persona.core.contracts.generated.TodoLineArg
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoStepCount
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.parseTime

// Server-authoritative To-dos list projection (#18023, #10226, schema/wire/todo-view.schema.json):
// When the hub advertises `todo_view` and a row carries a known `TodoSummary`, the row's section, rank,
// open/closed state, marks (`can_wait`, `inactive`, `seen`), asks, steps, and line come directly from the hub.
// Any row from an older manager (view == null) or carrying an unknown closed enum falls back losslessly
// to client `triageTodos`, preserving related-row merging and recency order without dropping rows.

private val SECTION_ORDER: Map<TodoListSection, Int> =
    TodoListSection.ALL.withIndex().associate { (index, section) -> section to index }

private fun timeMs(at: String?): Long = parseTime(at)?.toEpochMilli() ?: 0L

/** True when [view] carries known closed-enum values for phase, section, and reason (never `Unknown`). */
fun isKnownTodoView(view: TodoSummary?): Boolean =
    view != null &&
        view.phase !is TodoPhase.Unknown &&
        view.section !is TodoListSection.Unknown &&
        view.reason !is TodoReason.Unknown

/**
 * Whether server-authoritative `todo_view` projection is enabled for the active hub capabilities:
 * - When [features] is non-null (connected or test store), requires [TODO_VIEW_FEATURE].
 * - When [features] is null (standalone/preview without a store), enables per-row `todo.view` when present.
 */
fun isTodoViewEnabled(features: Set<String>?): Boolean =
    features == null || TODO_VIEW_FEATURE in features

/** Whether a server section starts folded: Can wait (quiet fold under Needs you), Someday, and Done. */
fun TodoListSection.startsFolded(): Boolean =
    this == TodoListSection.CanWait || this == TodoListSection.Someday || this == TodoListSection.Done

/** Maps a legacy client [TriageSection] to its canonical [TodoListSection] and Inactive mark (Apple `TodoFiling`). */
fun TriageSection.toTodoListSection(): Pair<TodoListSection, Boolean> = when (this) {
    TriageSection.Waiting -> TodoListSection.NeedsYou to false
    TriageSection.Working -> TodoListSection.Working to false
    TriageSection.Pr -> TodoListSection.Waiting to false
    TriageSection.Other -> TodoListSection.Todo to false
    TriageSection.JustDone -> TodoListSection.JustFinished to false
    TriageSection.Check -> TodoListSection.Todo to false // A seen finished turn stays open for the owner to tick (finished_seen, #19378).
    TriageSection.Shelved -> TodoListSection.Todo to true
    TriageSection.Done, TriageSection.Cancelled -> TodoListSection.Done to false
}

/** Parsed epoch millis of `TodoSummary.nextChangeAt`, or null when absent or unreadable. */
fun TodoSummary.nextChangeAtMillis(): Long? = parseTime(nextChangeAt)?.toEpochMilli()

/**
 * Earliest upcoming `next_change_at` strictly after [nowMs] across known views in [todos],
 * used to schedule time-boundary re-evaluation and refresh.
 */
fun earliestUpcomingChangeAt(todos: List<Todo>, nowMs: Long): Long? {
    var earliest: Long? = null
    for (todo in todos) {
        val view = todo.view ?: continue
        if (!isKnownTodoView(view)) continue
        val at = view.nextChangeAtMillis() ?: continue
        if (at > nowMs && (earliest == null || at < earliest)) earliest = at
    }
    return earliest
}

/** True when any known view in [todos] has reached or passed its half-open `next_change_at` boundary at [nowMs]. */
fun hasExpiredTodoView(todos: List<Todo>, nowMs: Long): Boolean =
    todos.any { todo ->
        val view = todo.view
        isKnownTodoView(view) && (view!!.nextChangeAtMillis()?.let { it <= nowMs } == true)
    }

/**
 * Evaluates a known [view] against its half-open `next_change_at` window at [nowMs] (spec/fixtures/todo-view/README.md).
 * Before `next_change_at`, returns [view] unchanged. At or past `next_change_at`, applies deterministic time-only
 * transitions locally so the list updates without waiting for a hub push; returns null for complex boundaries
 * (such as PR fact expiry or step-rolled-up windows) so the row falls back cleanly until the hub refreshes.
 */
fun effectiveTodoView(todo: Todo, view: TodoSummary, nowMs: Long): TodoSummary? {
    val boundary = view.nextChangeAtMillis() ?: return view
    if (nowMs < boundary) return view
    val nowIso = Instant.ofEpochMilli(nowMs).toString()
    return when {
        view.section == TodoListSection.NeedsYou && view.reason == TodoReason.FailedStart ->
            view.copy(
                phase = TodoPhase.Todo,
                section = TodoListSection.Todo,
                reason = TodoReason.Rest,
                line = null,
                asks = null,
                inactive = view.since ?: todo.doneAt ?: nowIso,
                nextChangeAt = null,
            )
        view.section == TodoListSection.Working &&
            view.reason == TodoReason.PersonaWorking &&
            view.line?.key == TodoLineKey.FailedStart.raw ->
            view.copy(
                phase = TodoPhase.Todo,
                section = TodoListSection.Todo,
                reason = TodoReason.Rest,
                line = null,
                asks = null,
                inactive = view.since ?: todo.doneAt ?: nowIso,
                nextChangeAt = null,
            )
        view.section == TodoListSection.JustFinished && view.reason == TodoReason.ClosedUnseen ->
            view.copy(
                phase = TodoPhase.Done,
                section = TodoListSection.Done,
                reason = if (todo.isCancelled) TodoReason.Canceled else TodoReason.Completed,
                nextChangeAt = null,
            )
        view.section == TodoListSection.JustFinished && view.reason == TodoReason.FinishedRecent ->
            view.copy(
                phase = TodoPhase.Todo,
                section = TodoListSection.Todo,
                reason = TodoReason.FinishedSeen,
                line = TodoLine(
                    key = TodoLineKey.FinishedSeen.raw,
                    args = view.since?.let { mapOf(TodoLineArg.AT to it) },
                ),
                nextChangeAt = null,
            )
        view.section == TodoListSection.Someday && view.reason == TodoReason.Deferred ->
            view.copy(
                phase = TodoPhase.Todo,
                section = TodoListSection.Todo,
                reason = TodoReason.Rest,
                line = null,
                nextChangeAt = null,
            )
        view.section == TodoListSection.Todo && view.inactive.isNullOrEmpty() ->
            view.copy(
                inactive = todo.updatedAt ?: view.since ?: nowIso,
                nextChangeAt = null,
            )
        view.section == TodoListSection.Waiting && view.reason == TodoReason.UsageLimit ->
            view.copy(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.Interrupted,
                line = view.line?.args?.get(TodoLineArg.RUN)?.let { run ->
                    TodoLine(key = TodoLineKey.Interrupted.raw, args = mapOf(TodoLineArg.RUN to run))
                },
                nextChangeAt = null,
            )
        view.section == TodoListSection.Working && view.reason == TodoReason.Background ->
            view.copy(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.Interrupted,
                line = view.line?.args?.get(TodoLineArg.RUN)?.let { run ->
                    TodoLine(key = TodoLineKey.Interrupted.raw, args = mapOf(TodoLineArg.RUN to run))
                },
                nextChangeAt = null,
            )
        else -> null
    }
}

/**
 * True when a Working task is being handled by its supervisor (#17453):
 * - Either pending cards on its runs are all held by the supervisor (`isSupervisorHandling`), or
 * - Its authoritative `todo_view` places it in `Working` with `PersonaWorking` for a supervised failed start
 *   or a run whose pending card is held/delegating rather than a plain Persona assistant session.
 */
fun Todo.isSupervisorHandlingView(
    view: TodoSummary?,
    triageStatus: TriageStatus,
    lookup: (SessionKey) -> Session?,
    pendingCards: Map<SessionKey, List<Interaction>>,
): Boolean {
    if (isSupervisorHandling(triageStatus, pendingCards)) return true
    if (view == null || view.section != TodoListSection.Working || view.reason != TodoReason.PersonaWorking) {
        return false
    }
    if (view.line?.key == TodoLineKey.FailedStart.raw || !startError.isNullOrEmpty()) return true
    return currentAgents.any { agent ->
        if (!agent.startError.isNullOrEmpty()) return@any false
        val owner = cardOwner(agent.key, pendingCards)
        if (owner == CardOwner.Supervisor || owner == CardOwner.Assistant) return@any true
        val session = lookup(agent.key)
        session != null && (session.agentState == AgentState.NeedsYou || session.pendingInteractions > 0 || session.status == "blocked")
    }
}

/** True when an open to-do awaits Start on a cross-conversation open [TaskPlan] or server `StepsProposed`. */
fun Todo.hasOpenPendingPlan(plans: Collection<TaskPlan>, view: TodoSummary?): Boolean {
    if (view?.reason == TodoReason.StepsProposed) return true
    if (isDone || isCancelled) return false
    val linkedPlanId = planId?.takeIf(String::isNotBlank)
    return plans.any { plan ->
        if (!plan.isPendingStart) return@any false
        (linkedPlanId != null && plan.id == linkedPlanId) ||
            plan.tasks.any { it.todoId == id }
    }
}

/** One projected row in the To-dos list, backed either by authoritative server `todo.view` or legacy fallback. */
data class TodoProjectedRow(
    val key: String,
    val todo: Todo,
    val section: TodoListSection,
    val byView: Boolean,
    val view: TodoSummary?,
    val rank: Int,
    val closed: Boolean,
    val inactive: Boolean,
    val canWait: Boolean,
    val seen: Boolean,
    val supervisorHandling: Boolean,
    val needsStartPlan: Boolean,
    val asks: List<OwnerAsk>,
    val steps: TodoStepCount?,
    val last: Long,
    val members: List<Todo> = listOf(todo),
    val legacyTriage: Map<String, Triage> = emptyMap(),
)

/**
 * Complete To-dos list projection combining server-authoritative `todo.view` rows with lossless fallback
 * to legacy [triageTodos] for rows without a readable view or hubs without `todo_view`.
 */
data class TodoViewProjection(
    val useView: Boolean,
    val sections: Map<TodoListSection, List<TodoProjectedRow>>,
    val sectionCounts: Map<TodoListSection, Int>,
    val openCount: Int,
    val needsYouCount: Int,
    val inProgressCount: Int,
    val nextChangeAtMs: Long?,
    val hasExpiredView: Boolean,
    val legacy: TriageResult,
) {
    fun rows(section: TodoListSection): List<TodoProjectedRow> = sections[section].orEmpty()

    fun listed(section: TodoListSection): Int = sectionCounts[section] ?: 0

    /**
     * Returns this projection with to-dos in [ids] omitted (e.g. rows already shown under Direction sections).
     * Fallback merged rows keep their remaining members and re-anchor under their new lead.
     */
    fun without(ids: Set<String>): TodoViewProjection {
        if (ids.isEmpty()) return this
        val filteredSections = LinkedHashMap<TodoListSection, MutableList<TodoProjectedRow>>(TodoListSection.ALL.size)
        TodoListSection.ALL.forEach { filteredSections[it] = mutableListOf() }
        for (section in TodoListSection.ALL) {
            for (row in sections[section].orEmpty()) {
                val keptMembers = row.members.filterNot { it.id in ids }
                when {
                    keptMembers.isEmpty() -> continue
                    keptMembers.size == row.members.size -> filteredSections.getValue(section).add(row)
                    else -> {
                        val lead = keptMembers.first()
                        val leadTriage = row.legacyTriage[lead.id]
                        val (mappedSection, mappedInactive) = leadTriage?.section?.toTodoListSection()
                            ?: (row.section to row.inactive)
                        val keptTriage = keptMembers.mapNotNull { m -> row.legacyTriage[m.id]?.let { m.id to it } }.toMap()
                        filteredSections.getValue(mappedSection).add(
                            row.copy(
                                key = lead.id,
                                todo = lead,
                                section = mappedSection,
                                closed = !lead.checksAsOpen(leadTriage),
                                inactive = mappedInactive,
                                last = keptTriage.values.maxOfOrNull { it.last } ?: row.last,
                                members = keptMembers,
                                legacyTriage = keptTriage,
                            )
                        )
                    }
                }
            }
        }
        val counts = TodoListSection.ALL.associateWith { section ->
            filteredSections.getValue(section).sumOf { it.members.size }
        }
        return copy(
            sections = filteredSections,
            sectionCounts = counts,
            legacy = legacy.without(ids),
        )
    }

    /**
     * Indexes every projected to-do individually by its id, unmerging any legacy fallback group so callers that
     * preserve hub-owned order (such as By due date) never nest or reorder members.
     */
    fun unmergedRowsById(): Map<String, TodoProjectedRow> {
        val result = LinkedHashMap<String, TodoProjectedRow>()
        for (row in sections.values.flatten()) {
            for (member in row.members) {
                if (member.id in result) continue
                result[member.id] = if (member.id == row.todo.id) {
                    if (row.members.size == 1) row else row.copy(key = member.id, members = listOf(member))
                } else {
                    val triage = row.legacyTriage[member.id]
                    val (mappedSection, mappedInactive) = triage?.section?.toTodoListSection()
                        ?: (row.section to row.inactive)
                    row.copy(
                        key = member.id,
                        todo = member,
                        section = mappedSection,
                        closed = !member.checksAsOpen(triage),
                        inactive = mappedInactive,
                        last = triage?.last ?: row.last,
                        members = listOf(member),
                        legacyTriage = triage?.let { mapOf(member.id to it) } ?: emptyMap(),
                    )
                }
            }
        }
        return result
    }
}

/**
 * Projects [todos] using server-authoritative `todo.view` when [features] enables `todo_view` and rows
 * provide known [TodoSummary] values; falls back losslessly to client [triageTodos] for any row without
 * a view or carrying an unknown enum value, and keeps full legacy behavior when `todo_view` is disabled
 * or no row has a known view.
 */
fun projectTodos(
    todos: List<Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long,
    restored: Map<String, Long> = emptyMap(),
    quiet: Boolean = true,
    zone: ZoneId = ZoneId.systemDefault(),
    known: Set<String>? = null,
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    features: Set<String>? = null,
    plans: Collection<TaskPlan> = emptyList(),
): TodoViewProjection {
    val list = if (quiet) todos else todos.filter { !it.quiet }
    val legacy = triageTodos(
        todos = list,
        lookup = lookup,
        now = now,
        restored = restored,
        quiet = true,
        zone = zone,
        known = known,
        pendingCards = pendingCards,
    )
    val enabled = isTodoViewEnabled(features)
    val anyKnown = enabled && list.any { isKnownTodoView(it.view) }
    val nextChangeAt = if (anyKnown) earliestUpcomingChangeAt(list, now) else null
    val expired = anyKnown && hasExpiredTodoView(list, now)

    val viewedBySection = LinkedHashMap<TodoListSection, MutableList<TodoProjectedRow>>(TodoListSection.ALL.size)
    val fallbackBySection = LinkedHashMap<TodoListSection, MutableList<TodoProjectedRow>>(TodoListSection.ALL.size)
    TodoListSection.ALL.forEach {
        viewedBySection[it] = mutableListOf()
        fallbackBySection[it] = mutableListOf()
    }

    fun isSuppressedInactive(todo: Todo, view: TodoSummary): Boolean {
        if (view.inactive.isNullOrEmpty()) return false
        val localRestored = restored[todo.id] ?: 0L
        return localRestored > timeMs(todo.restoredAt) && now - localRestored < SHELVE_AFTER_MS
    }

    fun fallbackRowFromGroup(members: List<Todo>, triageMap: Map<String, Triage>): TodoProjectedRow {
        val lead = members.first()
        val leadTriage = triageMap.getValue(lead.id)
        val (section, inactive) = leadTriage.section.toTodoListSection()
        val status = lead.triageStatus(lookup, now, pendingCards)
        return TodoProjectedRow(
            key = lead.id,
            todo = lead,
            section = section,
            byView = false,
            view = null,
            rank = Int.MAX_VALUE,
            closed = !lead.checksAsOpen(leadTriage),
            inactive = inactive,
            canWait = false,
            seen = !lead.showsJustFinished(leadTriage, now),
            supervisorHandling = lead.isSupervisorHandling(status, pendingCards),
            needsStartPlan = lead.hasOpenPendingPlan(plans, null),
            asks = emptyList(),
            steps = null,
            last = members.maxOf { triageMap.getValue(it.id).last },
            members = members,
            legacyTriage = members.associate { it.id to triageMap.getValue(it.id) },
        )
    }

    for (legacySection in TriageSection.entries) {
        for (group in legacy.rows(legacySection)) {
            if (!anyKnown) {
                val row = fallbackRowFromGroup(group.members, group.triage)
                fallbackBySection.getValue(row.section).add(row)
                continue
            }
            val fallbackMembers = mutableListOf<Todo>()
            for (member in group.members) {
                val rawView = member.view
                val effective = if (isKnownTodoView(rawView)) effectiveTodoView(member, rawView!!, now) else null
                if (effective == null || !isKnownTodoView(effective)) {
                    fallbackMembers += member
                    continue
                }
                val suppressedInactive = isSuppressedInactive(member, effective)
                val inactive = !effective.inactive.isNullOrEmpty() && !suppressedInactive
                val triageStatus = member.triageStatus(lookup, now, pendingCards)
                val localRestored = restored[member.id] ?: 0L
                val last = timeMs(effective.since).takeIf { it > 0L }
                    ?: group.triage[member.id]?.last?.takeIf { it > 0L }
                    ?: member.lastActivity(lookup, localRestored)
                val row = TodoProjectedRow(
                    key = member.id,
                    todo = member,
                    section = effective.section,
                    byView = true,
                    view = effective,
                    rank = effective.rank,
                    closed = effective.phase == TodoPhase.Done,
                    inactive = inactive,
                    canWait = effective.canWait == true || effective.section == TodoListSection.CanWait,
                    seen = effective.seen == true,
                    supervisorHandling = member.isSupervisorHandlingView(effective, triageStatus, lookup, pendingCards),
                    needsStartPlan = member.hasOpenPendingPlan(plans, effective),
                    asks = effective.asks.orEmpty(),
                    steps = effective.steps?.takeIf { it.total > 0 },
                    last = last,
                    members = listOf(member),
                    legacyTriage = group.triage[member.id]?.let { mapOf(member.id to it) } ?: emptyMap(),
                )
                viewedBySection.getValue(effective.section).add(row)
            }
            if (fallbackMembers.isNotEmpty()) {
                val row = fallbackRowFromGroup(fallbackMembers, group.triage)
                fallbackBySection.getValue(row.section).add(row)
            }
        }
    }

    val viewedOrder = compareBy<TodoProjectedRow>(
        { SECTION_ORDER[it.section] ?: Int.MAX_VALUE },
        { it.rank },
        { it.todo.manager.orEmpty() },
        { it.todo.id },
    )
    val fallbackOrder = compareByDescending<TodoProjectedRow> { it.last }.thenBy { it.key }

    val sections = LinkedHashMap<TodoListSection, List<TodoProjectedRow>>(TodoListSection.ALL.size)
    val sectionCounts = LinkedHashMap<TodoListSection, Int>(TodoListSection.ALL.size)
    var openCount = 0
    var needsYouCount = 0
    var inProgressCount = 0

    for (section in TodoListSection.ALL) {
        val merged = viewedBySection.getValue(section).sortedWith(viewedOrder) +
            fallbackBySection.getValue(section).sortedWith(fallbackOrder)
        sections[section] = merged
        val count = merged.sumOf { it.members.size }
        sectionCounts[section] = count
        for (row in merged) {
            if (!row.closed && section != TodoListSection.Someday) {
                openCount += row.members.size
            }
            if (section == TodoListSection.NeedsYou) {
                needsYouCount += row.members.count { !it.quiet }
            }
            if (section == TodoListSection.Working || section == TodoListSection.Waiting) {
                inProgressCount += row.members.size
            }
        }
    }

    return TodoViewProjection(
        useView = anyKnown,
        sections = sections,
        sectionCounts = sectionCounts,
        openCount = openCount,
        needsYouCount = needsYouCount,
        inProgressCount = inProgressCount,
        nextChangeAtMs = nextChangeAt,
        hasExpiredView = expired,
        legacy = legacy,
    )
}

/**
 * Orders projected rows inside one section according to [sort]:
 * [TodoListSort.Recent] preserves server `rank` order (followed by fallback recency order);
 * [TodoListSort.Due] and [TodoListSort.Priority] sort stably while keeping server rank order on ties.
 */
fun sortedProjectedRows(
    rows: List<TodoProjectedRow>,
    sort: TodoListSort,
    zone: ZoneId,
): List<TodoProjectedRow> {
    if (sort == TodoListSort.Recent) return rows
    fun due(r: TodoProjectedRow) = r.members.mapNotNull { it.dueBy(zone) }.minOrNull() ?: Instant.MAX
    fun priority(r: TodoProjectedRow) = r.members.minOfOrNull { it.priorityRank() } ?: 1
    val order = if (sort == TodoListSort.Priority) {
        compareBy<TodoProjectedRow>(::priority).thenBy(::due)
    } else {
        compareBy(::due)
    }
    return rows.sortedWith(order)
}

/**
 * Counts to-dos in [todos] omitted by [shown] that require urgent owner attention (`NeedsYou`),
 * honoring server-authoritative `todo.view` when enabled (excluding `CanWait` and supervisor-held rows)
 * and falling back to [hiddenWaiting] otherwise.
 */
fun hiddenNeedsYou(
    todos: List<Todo>,
    shown: List<Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long,
    restored: Map<String, Long> = emptyMap(),
    zone: ZoneId = ZoneId.systemDefault(),
    superseded: Set<String> = supersededFailedStarts(todos),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    features: Set<String>? = null,
): Int {
    if (!isTodoViewEnabled(features) || todos.none { isKnownTodoView(it.view) }) {
        return hiddenWaiting(todos, shown, lookup, now, restored, zone, superseded, pendingCards)
    }
    val shownIds = shown.mapTo(HashSet()) { it.id }
    val projection = projectTodos(
        todos = todos,
        lookup = lookup,
        now = now,
        restored = restored,
        zone = zone,
        known = superseded,
        pendingCards = pendingCards,
        features = features,
    )
    return projection.rows(TodoListSection.NeedsYou).sumOf { row ->
        row.members.count { it.id !in shownIds }
    }
}
