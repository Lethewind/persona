package persona.core.domain.tasks

import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskStartQueue
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.parseTime

/**
 * Structured one-line status/blocker summary for a top-level overview item.
 * Rendered into localized copy by the UI layer without exposing raw session IDs or hostnames.
 */
sealed interface OverviewSummary {
    /** An active child task (or standalone task) is making progress. */
    data class ActiveChild(val childTitle: String, val text: String?) : OverviewSummary
    /** Waiting on one or more open prerequisite tasks referenced via `after`. */
    data class WaitingAfter(val titles: List<String>) : OverviewSummary
    /** Waiting or blocked on an external pull request state. */
    data class ExternalPr(val status: TodoRestStatus) : OverviewSummary
    /** Parked or waiting on an external condition. */
    data class ExternalWait(val reason: String?, val wait: TodoWait? = null) : OverviewSummary
    /** Fallback: first non-blank line of notes. */
    data class NoteLine(val text: String) : OverviewSummary
}

/** One step inside an expanded overview item, preserving direct navigation to its bound Agent. */
data class OverviewStep(
    val todo: Todo,
    val done: Boolean,
    val cancelled: Boolean,
    val status: TriageStatus,
    val restStatus: TodoRestStatus?,
    val waiting: Boolean,
    val queued: Boolean = false,
    val waitingOnTitles: List<String> = emptyList(),
    val activity: BackgroundWork?,
    val supervisorReview: Boolean,
    val supervisorHandling: Boolean,
    val agentKey: SessionKey?,
    val agentTitle: String?,
    val passiveExternal: Boolean = false,
    val externalWaitReason: String? = null,
)

/** A top-level work item rolled up from its `partOf` descendants (or a standalone top-level task). */
data class OverviewItem(
    val id: String,
    val root: Todo,
    val title: String,
    val doneCount: Int,
    val totalCount: Int,
    val ratio: Float,
    val active: Boolean,
    val queued: Boolean = false,
    val passiveExternal: Boolean,
    val waitingOnTitles: List<String> = emptyList(),
    val summary: OverviewSummary?,
    val steps: List<OverviewStep>,
    val primaryAgentKey: SessionKey?,
    val primaryAgentTitle: String?,
    val latestAt: Long,
)

/** Top-level overview projection for the chat Running tray, isomorphic with the web overview semantics. */
data class RunningOverview(
    val activeItems: List<OverviewItem>,
    val externalItems: List<OverviewItem>,
    val standaloneAgents: List<RunningEntry.Agent>,
    val queuedItems: List<OverviewItem> = emptyList(),
    val notStarted: List<RunningEntry.Task> = emptyList(),
) {
    val activeCount: Int get() = activeItems.size + standaloneAgents.size
    val queuedCount: Int get() = queuedItems.size
    val externalCount: Int get() = externalItems.size
    val isEmpty: Boolean get() = activeItems.isEmpty() && queuedItems.isEmpty() && externalItems.isEmpty() && standaloneAgents.isEmpty() && notStarted.isEmpty()
}

/** A queued task row in the Running tray Details view, carrying any unmet prerequisite titles. */
data class QueuedRunningTask(
    val entry: RunningEntry.Task,
    val waitingOnTitles: List<String>,
)

/** Partition of Running tray Details entries into active/non-queued items and natively queued tasks. */
data class RunningDetailsPartition(
    val active: List<RunningEntry>,
    val queued: List<QueuedRunningTask>,
    val notStarted: List<RunningEntry.Task> = emptyList(),
)

internal val EXTERNAL_PR_STATUSES = setOf(
    TodoRestStatus.PrConflicts,
    TodoRestStatus.PrChangesRequested,
    TodoRestStatus.PrChecksFailed,
    TodoRestStatus.PrInReview,
    TodoRestStatus.PrChecksPending,
    TodoRestStatus.PrWaitingMerge,
)

/** True when this rest status represents an open external PR wait or blocker. */
val TodoRestStatus.isExternalPr: Boolean get() = this in EXTERNAL_PR_STATUSES

private val PASSIVE_EXTERNAL_STATUSES = EXTERNAL_PR_STATUSES + setOf(
    TodoRestStatus.ParkedMergeReview,
    TodoRestStatus.Parked,
)

private val NON_QUEUED_STATUSES = setOf(
    TriageStatus.NeedsYou,
    TriageStatus.Interrupted,
    TriageStatus.Failed,
    TriageStatus.UsageLimit,
    TriageStatus.Done,
)

private val PR_SEVERITY_ORDER = listOf(
    TodoRestStatus.PrConflicts,
    TodoRestStatus.PrChangesRequested,
    TodoRestStatus.PrChecksFailed,
    TodoRestStatus.PrInReview,
    TodoRestStatus.PrChecksPending,
    TodoRestStatus.PrWaitingMerge,
)

/**
 * Walks `partOf` upward to the highest open ancestor (an open concern `kind == "concern"` or a top-level
 * open task with no open parent in [byId]), with cycle protection.
 */
internal fun resolveTopLevelOpenRoot(todo: Todo, byId: Map<String, Todo>): Todo {
    val visited = HashSet<String>()
    var current = todo
    visited += current.id
    while (true) {
        val parentId = current.partOf?.trim()?.takeIf(String::isNotEmpty) ?: return current
        if (parentId in visited) return current
        val parent = byId[parentId] ?: return current
        if (parent.isDone || parent.isCancelled) return current
        visited += parent.id
        current = parent
        if (parent.kind == "concern") return parent
    }
}

/** Returns clean, deduplicated titles of open prerequisite to-dos blocking [todo] via `after` or `prerequisite_blockers`. */
fun unmetPrerequisiteTitles(todo: Todo, byId: Map<String, Todo>): List<String> =
    unmetPrerequisiteTitles(todo, byId, excludeIds = emptySet())

internal fun unmetPrerequisiteTitles(
    todo: Todo,
    byId: Map<String, Todo>,
    excludeIds: Set<String>,
): List<String> {
    if (todo.isDone || todo.isCancelled) return emptyList()
    val titles = LinkedHashSet<String>()
    val ids = LinkedHashSet<String>()
    for (depId in todo.after) depId.trim().takeIf(String::isNotEmpty)?.let { ids += it }
    for (depId in todo.prerequisiteBlockers.orEmpty()) depId.trim().takeIf(String::isNotEmpty)?.let { ids += it }
    for (depId in ids) {
        if (depId in excludeIds) continue
        val dep = byId[depId] ?: continue
        if (!dep.isDone && !dep.isCancelled) {
            dep.title.trim().takeIf(String::isNotEmpty)?.let { titles += it }
        }
    }
    return titles.toList()
}

private fun hasUnmetPrerequisites(todo: Todo, byId: Map<String, Todo>): Boolean {
    if (todo.isDone || todo.isCancelled) return false
    return todo.after.any { raw ->
        val id = raw.trim()
        if (id.isEmpty()) return@any false
        val dep = byId[id] ?: return@any false
        !dep.isDone && !dep.isCancelled
    } || todo.prerequisiteBlockers.orEmpty().any { raw ->
        val id = raw.trim()
        if (id.isEmpty()) return@any false
        val dep = byId[id]
        dep == null || (!dep.isDone && !dep.isCancelled)
    }
}

private fun isNeedsStartTodo(todo: Todo, plans: Collection<TaskPlan>): Boolean {
    if (todo.view?.reason == TodoReason.StepsProposed) return true
    val planId = todo.planId?.takeIf(String::isNotBlank) ?: return false
    return plans.any { it.id == planId && it.isPendingStart }
}

internal fun planStartQueueFor(todo: Todo, plans: Collection<TaskPlan>): TaskStartQueue? {
    val id = todo.id.takeIf(String::isNotBlank) ?: return null
    for (plan in plans) {
        if (plan.state != "started") continue
        if (!todo.planId.isNullOrBlank() && todo.planId != plan.id) continue
        for (task in plan.tasks) {
            if (task.todoId == id) {
                val q = task.queue ?: continue
                if (!q.key.isNullOrBlank() || q.reason.isNotBlank()) return q
            }
        }
    }
    return null
}

internal fun unmetPrerequisiteIds(todo: Todo, byId: Map<String, Todo>): Set<String> {
    if (todo.isDone || todo.isCancelled) return emptySet()
    val ids = LinkedHashSet<String>()
    for (raw in todo.after) {
        val id = raw.trim()
        if (id.isEmpty()) continue
        val dep = byId[id] ?: continue
        if (!dep.isDone && !dep.isCancelled) ids += id
    }
    for (raw in todo.prerequisiteBlockers.orEmpty()) {
        val id = raw.trim()
        if (id.isEmpty()) continue
        val dep = byId[id]
        if (dep == null || (!dep.isDone && !dep.isCancelled)) ids += id
    }
    return ids
}

internal fun isInternalPrerequisiteHold(
    todo: Todo,
    byId: Map<String, Todo>,
    restStatus: TodoRestStatus?,
): Boolean {
    if (restStatus in EXTERNAL_PR_STATUSES) return false
    if (todo.view?.section == TodoListSection.CanWait) return false
    val wait = todo.wait ?: return false
    if (wait.kind != TodoWaitKind.TodoHandoff) return false
    val unmetIds = unmetPrerequisiteIds(todo, byId)
    if (unmetIds.isEmpty()) return false
    val handoffTarget = wait.handoffTodoId?.raw?.trim()?.takeIf(String::isNotEmpty)
    return handoffTarget == null || handoffTarget in unmetIds
}

private fun hasLegacyExternalAgentBlock(todo: Todo, lookup: (SessionKey) -> Session?): Boolean =
    todo.currentAgents.any { agent ->
        val s = lookup(agent.key) ?: return@any false
        s.work?.phase == "blocked" && s.work?.on == "external"
    }

private fun isTodoPassiveExternal(
    todo: Todo,
    restStatus: TodoRestStatus?,
    byId: Map<String, Todo> = emptyMap(),
    lookup: (SessionKey) -> Session? = { null },
): Boolean {
    if (todo.isDone || todo.isCancelled) return false
    if (hasLegacyExternalAgentBlock(todo, lookup)) return true
    if (isInternalPrerequisiteHold(todo, byId, restStatus)) return false
    if (todo.supervision?.state == "parked") return true
    if (todo.wait != null) return true
    if (restStatus in PASSIVE_EXTERNAL_STATUSES) return true
    val view = todo.view
    if (view != null) {
        if (view.reason == TodoReason.Parked) return true
        if (view.section == TodoListSection.CanWait) return true
        if (view.section == TodoListSection.Waiting && view.reason != TodoReason.Queued && view.reason != TodoReason.StepsProposed) return true
    }
    return false
}

private fun hasActiveDescendant(
    parentId: String,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
    visited: MutableSet<String>,
): Boolean {
    if (!visited.add(parentId)) return false
    for (td in byId.values) {
        if (td.id == parentId || td.isDone || td.isCancelled) continue
        if (td.partOf?.trim() != parentId) continue
        val hasWorking = td.currentAgents.any { agent ->
            val s = lookup(agent.key) ?: return@any false
            s.agentState == AgentState.Working || s.starting || s.waitsWithoutBackground() || s.waitsInBackground
        }
        if (hasWorking || hasActiveDescendant(td.id, byId, lookup, visited)) return true
    }
    return false
}

private fun todoHasRunningOrWaitingAgent(
    todo: Todo,
    runningEntry: RunningEntry.Task?,
    status: TriageStatus,
    waiting: Boolean,
    lookup: (SessionKey) -> Session?,
): Boolean {
    if (runningEntry?.activity != null || runningEntry?.supervisorHandling == true || runningEntry?.supervisorReview == true) {
        return true
    }
    if (status == TriageStatus.Working || waiting) return true
    return todo.currentAgents.any { agent ->
        val s = lookup(agent.key) ?: return@any false
        s.agentState == AgentState.Working || s.starting || s.waitsWithoutBackground() || s.waitsInBackground
    }
}

/**
 * Classifies whether an open to-do should be shown in the native **Queued** state in the In progress drawer:
 * open, no active running/background-waiting Agent, not waiting for the user to click Start (`needs_start`),
 * not parked or externally waiting, with an unmet prerequisite, a projected queue state, or a plan start queue.
 */
fun isQueuedTodo(
    todo: Todo,
    runningEntry: RunningEntry.Task? = null,
    byId: Map<String, Todo> = emptyMap(),
    lookup: (SessionKey) -> Session?,
    now: Long = System.currentTimeMillis(),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    plans: Collection<TaskPlan> = emptyList(),
): Boolean {
    if (todo.isDone || todo.isCancelled) return false
    val status = runningEntry?.status ?: todo.triageStatus(lookup, now, pendingCards)
    if (status in NON_QUEUED_STATUSES) return false

    val activity = runningEntry?.activity ?: todo.backgroundWork(lookup)
    val waiting = runningEntry?.waiting
        ?: (activity == null && todo.activeAgents.mapNotNull { lookup(it.key) }.any { it.waitsWithoutBackground() || it.waitsInBackground })
    if (todoHasRunningOrWaitingAgent(todo, runningEntry, status, waiting, lookup)) return false
    if (hasActiveDescendant(todo.id, byId, lookup, HashSet())) return false

    if (isNeedsStartTodo(todo, plans)) return false
    val restStatus = todo.restStatus(lookup, now, pendingCards)
    if (isTodoPassiveExternal(todo, restStatus, byId, lookup)) return false
    if (runningEntry == null && todo.triage(lookup, now, pendingCards = pendingCards).section == TriageSection.Shelved) {
        return false
    }

    return hasUnmetPrerequisites(todo, byId) ||
        todo.view?.reason == TodoReason.Queued ||
        planStartQueueFor(todo, plans) != null
}

/**
 * Partitions Running tray Details entries into active/non-queued entries and natively queued tasks,
 * preserving order within each group and attaching concise unmet `after` prerequisite titles.
 */
fun partitionRunningDetails(
    running: List<RunningEntry>,
    allTodos: List<Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long = System.currentTimeMillis(),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    plans: Collection<TaskPlan> = emptyList(),
): RunningDetailsPartition {
    if (running.isEmpty()) return RunningDetailsPartition(emptyList(), emptyList())
    val byId = LinkedHashMap<String, Todo>(allTodos.size + running.size)
    for (td in allTodos) byId[td.id] = td
    for (entry in running) {
        if (entry is RunningEntry.Task) byId.putIfAbsent(entry.todo.id, entry.todo)
    }

    val active = mutableListOf<RunningEntry>()
    val queued = mutableListOf<QueuedRunningTask>()
    val notStarted = mutableListOf<RunningEntry.Task>()
    for (entry in running) {
        if (entry !is RunningEntry.Task) {
            active += entry
            continue
        }
        val todo = byId[entry.todo.id] ?: entry.todo
        when {
            isQueuedTodo(todo, entry, byId, lookup, now, pendingCards, plans) -> {
                queued += QueuedRunningTask(
                    entry = entry,
                    waitingOnTitles = unmetPrerequisiteTitles(todo, byId),
                )
            }
            isNotStartedPersonalTask(entry, byId, plans) -> {
                notStarted += entry
            }
            else -> active += entry
        }
    }
    return RunningDetailsPartition(active = active, queued = queued, notStarted = notStarted)
}

/**
 * Builds the deterministic top-level [RunningOverview] from [running] entries and the full [allTodos] list.
 *
 * - Rolls up `partOf` child tasks (including completed non-cancelled siblings) under their top-level open root.
 * - Keeps orphan tasks (no open parent) as their own row.
 * - Computes completion progress (`doneCount / totalCount`, `ratio`).
 * - Derives a single-line status/blocker summary with priority:
 *   active child status -> waiting `after` predecessor title -> external PR wait/conflict -> external/parked wait -> notes line 1.
 * - Separates natively queued items (no active running Agent, not parked/external, not needs_start) into [RunningOverview.queuedItems].
 * - Separates items with no active running Agent that are parked / waiting on external PR merge into [RunningOverview.externalItems].
 * - Never pulls a task tree filed under Parked ([parked], [AssistantEntries.parked]) back into In progress: an item whose
 *   root is parked is left out unless something in it runs or is under its supervisor's review, which brings it back.
 * - Preserves standalone [RunningEntry.Agent] entries.
 */
fun buildRunningOverview(
    running: List<RunningEntry>,
    allTodos: List<Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long = System.currentTimeMillis(),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    plans: Collection<TaskPlan> = emptyList(),
    parked: List<RunningEntry> = emptyList(),
): RunningOverview {
    val runningTasks = running.filterIsInstance<RunningEntry.Task>()
    val standaloneAgents = running.filterIsInstance<RunningEntry.Agent>()
    if (runningTasks.isEmpty()) {
        return RunningOverview(
            activeItems = emptyList(),
            externalItems = emptyList(),
            standaloneAgents = standaloneAgents,
            queuedItems = emptyList(),
        )
    }

    val byId = LinkedHashMap<String, Todo>(allTodos.size + runningTasks.size)
    for (td in allTodos) byId[td.id] = td
    for (entry in runningTasks) byId.putIfAbsent(entry.todo.id, entry.todo)

    val notStartedAll = runningTasks.filter { isNotStartedPersonalTask(it, byId, plans) }
    val notStartedIds = notStartedAll.mapTo(HashSet()) { it.todo.id }
    val runningById = runningTasks.associateBy { it.todo.id }
    val parkedIds = parked.mapNotNullTo(HashSet()) { (it as? RunningEntry.Task)?.todo?.id }
    val rootOrder = LinkedHashMap<String, Todo>()
    for (entry in runningTasks) {
        if (entry.todo.id in notStartedIds) continue
        val root = resolveTopLevelOpenRoot(entry.todo, byId)
        rootOrder.putIfAbsent(root.id, root)
    }

    // Collect all descendants (including completed non-cancelled children, excluding 48h+ shelved children
    // that are not in `running` so Overview and Details share the exact same inactivity boundary).
    val childrenByRoot = HashMap<String, MutableList<Todo>>()
    for (td in byId.values) {
        if (td.id in rootOrder) continue
        if (td.partOf.isNullOrBlank()) continue
        if (!td.isDone && !td.isCancelled && td.id !in runningById && td.id !in parkedIds &&
            td.wait == null && td.supervision?.state != "parked" &&
            td.triage(lookup, now, pendingCards = pendingCards).section == TriageSection.Shelved) {
            continue
        }
        val ancestor = resolveTopLevelOpenRoot(td, byId)
        if (ancestor.id in rootOrder && ancestor.id != td.id) {
            childrenByRoot.getOrPut(ancestor.id) { mutableListOf() }.add(td)
        }
    }

    val activeItems = mutableListOf<OverviewItem>()
    val queuedItems = mutableListOf<OverviewItem>()
    val externalItems = mutableListOf<OverviewItem>()

    for ((rootId, root) in rootOrder) {
        val rawChildren = childrenByRoot[rootId].orEmpty()
        val nonCancelledChildren = rawChildren.filterNot { it.isCancelled }
        val stepTodos = if (nonCancelledChildren.isNotEmpty()) nonCancelledChildren else listOf(root)

        val steps = stepTodos.map { td ->
            toOverviewStep(td, runningById[td.id], byId, lookup, now, pendingCards, plans)
        }.sortedWith(
            compareBy<OverviewStep> { stepSortRank(it) }
                .thenBy { parseTime(it.todo.createdAt)?.toEpochMilli() ?: Long.MAX_VALUE }
                .thenBy { it.todo.id }
        )

        val (doneCount, totalCount) = computeProgress(root, nonCancelledChildren, lookup)
        val ratio = if (totalCount > 0) (doneCount.toFloat() / totalCount.toFloat()).coerceIn(0f, 1f) else 0f

        val rootStep = toOverviewStep(root, runningById[root.id], byId, lookup, now, pendingCards, plans)
        val allRelevantSteps = if (nonCancelledChildren.isNotEmpty()) steps + rootStep else steps

        val hasActiveAgent = allRelevantSteps.any { isStepActivelyRunning(it, lookup) || it.supervisorReview }
        // the tree waits under Parked: not a second time here as waiting or queued
        if (rootId in parkedIds && !hasActiveAgent) continue
        val openSteps = allRelevantSteps.filter { !it.done && !it.cancelled }
        val isPassiveExternal = !hasActiveAgent && openSteps.any { isStepPassiveExternal(it, byId, lookup) }
        val isQueued = !hasActiveAgent && !isPassiveExternal && openSteps.isNotEmpty() && openSteps.any { it.queued }

        val treeNodeIds = buildTreeNodeIds(root, steps)
        val waitingOnTitles = LinkedHashSet<String>()
        for (td in openSteps.map { it.todo } + root) {
            waitingOnTitles += unmetPrerequisiteTitles(td, byId, excludeIds = treeNodeIds)
        }

        val summary = computeSummary(root, steps, byId, lookup, now, pendingCards, treeNodeIds)
        val (primaryAgentKey, primaryAgentTitle) = resolvePrimaryAgent(root, lookup)
        val latestAt = (listOf(root) + nonCancelledChildren).maxOfOrNull {
            parseTime(it.updatedAt)?.toEpochMilli() ?: parseTime(it.createdAt)?.toEpochMilli() ?: 0L
        } ?: 0L

        val item = OverviewItem(
            id = rootId,
            root = root,
            title = root.title.ifBlank { rootId },
            doneCount = doneCount,
            totalCount = totalCount,
            ratio = ratio,
            active = hasActiveAgent,
            queued = isQueued,
            passiveExternal = isPassiveExternal,
            waitingOnTitles = waitingOnTitles.toList(),
            summary = summary,
            steps = steps,
            primaryAgentKey = primaryAgentKey,
            primaryAgentTitle = primaryAgentTitle,
            latestAt = latestAt,
        )
        when {
            isPassiveExternal -> externalItems += item
            isQueued -> queuedItems += item
            else -> activeItems += item
        }
    }

    val comparator = compareByDescending<OverviewItem> { it.active }
        .thenByDescending { it.latestAt }
        .thenBy { it.id }

    val foldedNotStarted = notStartedAll.filter { entry ->
        resolveTopLevelOpenRoot(entry.todo, byId).id !in rootOrder
    }
    return RunningOverview(
        activeItems = activeItems.sortedWith(comparator),
        externalItems = externalItems.sortedWith(comparator),
        standaloneAgents = standaloneAgents,
        queuedItems = queuedItems.sortedWith(comparator),
        notStarted = foldedNotStarted,
    )
}

private fun toOverviewStep(
    todo: Todo,
    runningEntry: RunningEntry.Task?,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long,
    pendingCards: Map<SessionKey, List<Interaction>>,
    plans: Collection<TaskPlan>,
): OverviewStep {
    val status = runningEntry?.status ?: todo.triageStatus(lookup, now, pendingCards)
    val restStatus = todo.restStatus(lookup, now, pendingCards)
    val activity = runningEntry?.activity ?: todo.backgroundWork(lookup)
    val waiting = runningEntry?.waiting
        ?: (activity == null && todo.activeAgents.mapNotNull { lookup(it.key) }.any { it.waitsWithoutBackground() || it.waitsInBackground })
    val waitingOnTitles = unmetPrerequisiteTitles(todo, byId)
    val queued = isQueuedTodo(todo, runningEntry, byId, lookup, now, pendingCards, plans)
    val passiveExternal = isTodoPassiveExternal(todo, restStatus, byId, lookup)
    val externalWaitReason = if (passiveExternal) resolveExternalWaitReason(todo, lookup) else null
    val (agentKey, agentTitle) = resolvePrimaryAgent(todo, lookup)
    return OverviewStep(
        todo = todo,
        done = todo.isDone && !todo.isCancelled,
        cancelled = todo.isCancelled,
        status = status,
        restStatus = restStatus,
        waiting = waiting,
        queued = queued,
        waitingOnTitles = waitingOnTitles,
        activity = activity,
        supervisorReview = runningEntry?.supervisorReview == true,
        supervisorHandling = runningEntry?.supervisorHandling == true,
        agentKey = agentKey,
        agentTitle = agentTitle,
        passiveExternal = passiveExternal,
        externalWaitReason = externalWaitReason,
    )
}

private fun resolvePrimaryAgent(todo: Todo, lookup: (SessionKey) -> Session?): Pair<SessionKey?, String?> {
    val active = todo.currentAgents
    val chosen = active.firstOrNull { lookup(it.key)?.agentState == AgentState.Working }
        ?: active.firstOrNull { lookup(it.key) != null }
        ?: active.firstOrNull()
        ?: todo.agents.lastOrNull()
        ?: return null to null
    val session = lookup(chosen.key)
    val label = session?.displayTitle?.trim()?.takeIf(String::isNotEmpty)
        ?: chosen.title?.trim()?.takeIf(String::isNotEmpty)
    return chosen.key to label
}

private fun isStepActivelyRunning(step: OverviewStep, lookup: (SessionKey) -> Session?): Boolean {
    if (step.done || step.cancelled) return false
    if (step.activity != null || step.supervisorHandling) return true
    if (step.status == TriageStatus.Working && !step.waiting) return true
    return step.todo.currentAgents.any { agent ->
        val s = lookup(agent.key) ?: return@any false
        (s.agentState == AgentState.Working || s.starting) && !s.waitsWithoutBackground() && !s.waitsInBackground
    }
}

private fun isStepPassiveExternal(
    step: OverviewStep,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
): Boolean = isTodoPassiveExternal(step.todo, step.restStatus, byId, lookup)

private fun stepSortRank(step: OverviewStep): Int = when {
    step.done || step.cancelled -> 5
    step.activity != null || (step.status == TriageStatus.Working && !step.waiting) -> 0
    step.supervisorHandling || step.supervisorReview -> 1
    step.queued -> 2
    step.waiting || step.passiveExternal || step.restStatus != null -> 3
    else -> 4
}

private fun computeProgress(
    root: Todo,
    nonCancelledChildren: List<Todo>,
    lookup: (SessionKey) -> Session?,
): Pair<Int, Int> {
    if (nonCancelledChildren.isNotEmpty()) {
        val done = nonCancelledChildren.count { it.isDone }
        return done to nonCancelledChildren.size
    }
    val progress = root.supervision?.progress
    if (progress?.step != null && progress.steps != null && progress.steps > 0) {
        return progress.step.coerceIn(0, progress.steps) to progress.steps
    }
    val plan = root.currentAgents.firstNotNullOfOrNull { lookup(it.key)?.plan }
    if (plan != null && plan.total > 0) {
        return plan.done.coerceIn(0, plan.total) to plan.total
    }
    return (if (root.isDone) 1 else 0) to 1
}

private fun buildTreeNodeIds(root: Todo, steps: List<OverviewStep>): Set<String> =
    HashSet<String>(steps.size + 1).apply {
        add(root.id)
        for (step in steps) add(step.todo.id)
    }

private fun Todo.parkedReviewNote(): String? =
    if (supervision?.state == "parked") {
        supervision?.reviews?.lastOrNull { it.verdict == "parked" }?.note?.let(::sanitizeSummaryText)
    } else {
        null
    }

private fun resolveExternalWaitReason(
    todo: Todo,
    lookup: (SessionKey) -> Session?,
): String? {
    sanitizeSummaryText(todo.wait?.reason)?.let { return it }
    todo.parkedReviewNote()?.let { return it }
    return todo.currentAgents.firstNotNullOfOrNull { agent ->
        val session = lookup(agent.key) ?: return@firstNotNullOfOrNull null
        if (session.work?.phase == "blocked" && session.work?.on == "external") {
            sanitizeSummaryText(session.work?.wait ?: session.work?.line)
        } else {
            null
        }
    }
}

/** Returns a sanitized single-line external wait reason for [OverviewStep], if any. */
fun OverviewStep.resolvedExternalWaitReason(): String? =
    sanitizeSummaryText(externalWaitReason)
        ?: sanitizeSummaryText(todo.wait?.reason)
        ?: todo.parkedReviewNote()

private fun computeSummary(
    root: Todo,
    steps: List<OverviewStep>,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long,
    pendingCards: Map<SessionKey, List<Interaction>>,
    treeNodeIds: Set<String> = buildTreeNodeIds(root, steps),
): OverviewSummary? {
    val openSteps = steps.filter { !it.done && !it.cancelled }

    // 1. Active child task status
    val activeStep = openSteps.firstOrNull { isStepActivelyRunning(it, lookup) || it.supervisorReview }
    if (activeStep != null) {
        val leadSession = activeStep.agentKey?.let(lookup)
        val rawText = activeStep.todo.supervision?.progress?.text
            ?: leadSession?.activity
            ?: leadSession?.lastText
        val cleanText = sanitizeSummaryText(rawText)
        return OverviewSummary.ActiveChild(activeStep.todo.title, cleanText)
    }

    // 2. Waiting on open out-of-tree prerequisite `after` / `prerequisite_blockers` titles
    val openAfterTitles = LinkedHashSet<String>()
    for (td in openSteps.map { it.todo } + root) {
        openAfterTitles += unmetPrerequisiteTitles(td, byId, excludeIds = treeNodeIds)
    }
    if (openAfterTitles.isNotEmpty()) {
        return OverviewSummary.WaitingAfter(openAfterTitles.take(2))
    }

    // 3. External PR wait / conflict
    val rootRestStatus = root.restStatus(lookup, now, pendingCards)
    val prStatuses = (openSteps.mapNotNull { it.restStatus } + listOfNotNull(rootRestStatus))
        .filter { it in EXTERNAL_PR_STATUSES }
    if (prStatuses.isNotEmpty()) {
        val mostSevere = PR_SEVERITY_ORDER.first { it in prStatuses }
        return OverviewSummary.ExternalPr(mostSevere)
    }

    // 4. External / parked wait (ignoring internal in-tree prerequisite handoffs)
    val externalWaitTodos = (openSteps.map { it.todo to it.restStatus } + (root to rootRestStatus))
        .filter { (td, rs) ->
            !isInternalPrerequisiteHold(td, byId, rs) &&
                !(td.wait?.kind == TodoWaitKind.TodoHandoff && td.wait?.handoffTodoId?.raw?.trim() in treeNodeIds)
        }
        .map { it.first }
    val waitTodo = externalWaitTodos.firstOrNull { it.wait != null }
    val waitSource = waitTodo?.wait
    val waitReason = if (waitTodo != null) {
        resolveExternalWaitReason(waitTodo, lookup)
    } else {
        externalWaitTodos.firstNotNullOfOrNull { resolveExternalWaitReason(it, lookup) }
    }
    val hasExternalWait = waitSource != null || waitReason != null ||
        openSteps.any { it.passiveExternal || isStepPassiveExternal(it, byId, lookup) } ||
        isTodoPassiveExternal(root, rootRestStatus, byId, lookup)
    if (hasExternalWait) {
        return OverviewSummary.ExternalWait(waitReason, waitSource)
    }

    // 5. Fallback: first non-blank line of notes
    val noteLine = (listOf(root) + openSteps.map { it.todo })
        .firstNotNullOfOrNull { firstCleanNoteLine(it.notes) }
    if (noteLine != null) {
        return OverviewSummary.NoteLine(noteLine)
    }

    return null
}

private val SESSION_OR_MACHINE_TOKEN = Regex(
    """(?i)\b(?:session[_-]?id|machine[_-]?id)\s*[:=]\s*\S+|\b(?:ses|agy|codex|claude)_[a-z0-9_-]{6,}\b|\b(?:agy|todo)-[a-z0-9_-]{6,}\b|\btodo_[a-z0-9_-]{6,}\b|\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b""",
)

/** Collapses raw multi-line text into a single concise user-facing line with internal session/machine IDs stripped. */
fun sanitizeSummaryText(raw: String?): String? {
    val firstLine = raw?.lineSequence()
        ?.map { it.trim() }
        ?.firstOrNull { it.isNotEmpty() }
        ?: return null
    val cleaned = SESSION_OR_MACHINE_TOKEN.replace(firstLine, "").replace(Regex("""\s{2,}"""), " ").trim()
    return cleaned.takeIf(String::isNotEmpty)
}

/** Returns a copy of [wait] whose user-facing target and reason are single-line sanitized for overview display. */
fun sanitizeWaitForSummary(wait: TodoWait): TodoWait = wait.copy(
    waitingOn = sanitizeSummaryText(wait.waitingOn),
    reason = sanitizeSummaryText(wait.reason),
)

private fun firstCleanNoteLine(notes: String): String? = sanitizeSummaryText(notes)
