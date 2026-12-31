package persona.feature.chat

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import java.time.Instant
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.parseTime
import persona.core.designsystem.AssistantTrayMark
import persona.core.designsystem.AssistantTrayTone
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCollapsibleSectionHeader
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JRow
import persona.core.designsystem.JSpinner
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.naturalWaitSummary
import persona.core.designsystem.rowPadding
import persona.core.domain.tasks.BackgroundWork
import persona.core.domain.tasks.QueuedRunningTask
import persona.core.domain.tasks.RunningEntry
import persona.core.domain.tasks.TodoRestStatus
import persona.core.domain.tasks.TriageSection
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.backgroundWork
import persona.core.domain.tasks.isExternalPr
import persona.core.domain.tasks.isQueuedTodo
import persona.core.domain.tasks.partitionRunningDetails
import persona.core.domain.tasks.restStatus
import persona.core.domain.tasks.sanitizeSummaryText
import persona.core.domain.tasks.sanitizeWaitForSummary
import persona.core.domain.tasks.triage
import persona.core.domain.tasks.triageStatus
import persona.core.domain.tasks.unmetPrerequisiteTitles
import persona.core.domain.tasks.waitsInBackground
import persona.core.domain.tasks.waitsWithoutBackground

internal fun Todo.isUndispatchedRunningTodo(status: TriageStatus): Boolean =
    status == TriageStatus.NotStarted && agents.isEmpty() && planId.isNullOrBlank() &&
        startError.isNullOrBlank() && orphaned == null && view?.reason != TodoReason.StepsProposed

@Stable
internal class RunningTrayUiState {
    var expandedIds by mutableStateOf(emptySet<String>())
        private set
    var notStartedOpen by mutableStateOf(false)
        private set

    fun toggleRow(id: String) {
        expandedIds = if (id in expandedIds) expandedIds - id else expandedIds + id
    }

    fun toggleNotStarted() {
        notStartedOpen = !notStartedOpen
    }
}

@Composable
internal fun rememberRunningTrayUiState(): RunningTrayUiState = remember { RunningTrayUiState() }

@Composable
internal fun rememberRunningTrayProjection(
    entries: persona.core.domain.tasks.AssistantEntries,
    todos: List<Todo>,
    plans: Collection<TaskPlan>,
    requests: List<Interaction>,
    bySession: Map<SessionKey, Session>,
    nowMs: Long,
    serverRunningCount: Int? = null,
    uncountedKeys: Set<String> = emptySet(),
): RunningTrayProjection = remember(
    entries.running,
    entries.shelved,
    entries.runningRoots,
    todos,
    plans,
    requests,
    bySession,
    nowMs,
    serverRunningCount,
    uncountedKeys,
) {
    val clock = maxOf(nowMs, System.currentTimeMillis())
    buildRunningTrayProjection(
        running = entries.running,
        shelved = entries.shelved,
        allTodos = todos,
        lookup = { key -> bySession[persona.core.contracts.GroupKeys.rawKey(key)] },
        now = clock,
        pendingCards = persona.core.domain.tasks.indexPendingCards(requests),
        plans = plans,
        serverRunningCount = serverRunningCount,
        trayRoots = entries.runningRoots.takeIf { serverRunningCount != null },
        uncountedKeys = uncountedKeys,
    )
}

internal enum class RowStepState {
    Done,
    Working,
    Queued,
    Waiting,
    NeedsYou,
    Open,
    NotStarted,
    Shelved,
}

internal data class RowSubtaskStep(
    val todo: Todo,
    val title: String,
    val state: RowStepState,
    val statusText: String? = null,
    val waitingOnTitles: List<String> = emptyList(),
    val restStatus: TodoRestStatus? = null,
    val activity: BackgroundWork? = null,
    val supervisorReview: Boolean = false,
    val supervisorHandling: Boolean = false,
    val agentKey: SessionKey? = null,
    val passiveExternal: Boolean = false,
    val externalWaitReason: String? = null,
)

internal enum class RowPlanStepStatus {
    Done,
    InProgress,
    Pending,
    Skipped,
    Failed,
}

internal data class RowPlanStep(
    val text: String,
    val status: RowPlanStepStatus,
)

internal enum class RowStepCountSource {
    Subtasks,
    Steps,
    Checklist,
}

internal data class RowStepCount(
    val value: Int,
    val total: Int,
    val source: RowStepCountSource,
)

/**
 * What an In progress row opens onto in place (aligned with Web #24591 `buildRowSteps` and DESIGN_SYSTEM.md 4.8.0):
 * its `partOf` subtasks as steps, else its live Agent's checklist (`plan`), plus the Agent's own raw words
 * (`original`) kept off the collapsed row.
 */
internal data class RowSteps(
    val steps: List<RowSubtaskStep> = emptyList(),
    val planItems: List<RowPlanStep> = emptyList(),
    val original: String? = null,
    val count: RowStepCount? = null,
    val primaryAgentKey: SessionKey? = null,
    val primaryAgentLabel: String? = null,
    val activeSubtaskTitle: String? = null,
) {
    val hasExpandableContent: Boolean
        get() = steps.isNotEmpty() || planItems.isNotEmpty() || !original.isNullOrBlank()
}

private val RAW_ID_TOKEN = Regex(
    """(?i)\b(?:session[_-]?id|machine[_-]?id)\s*[:=]\s*\S+|\b(?:ses|agy|codex|claude)_[a-z0-9_-]{6,}\b|\b(?:agy|todo)-[a-z0-9_-]{6,}\b|\btodo_[a-z0-9_-]{6,}\b|\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b""",
)

/** Cleans raw agent words for the expanded Original section, stripping internal IDs while keeping multi-line text readable. */
internal fun sanitizeOriginalText(raw: String?): String? {
    val lines = raw?.lineSequence()
        ?.map { line ->
            RAW_ID_TOKEN.replace(line, "").replace(Regex("""\s{2,}"""), " ").trim()
        }
        ?.filter { it.isNotEmpty() }
        ?.toList()
        .orEmpty()
    if (lines.isEmpty()) return null
    return lines.joinToString("\n")
}

/**
 * Assigns each visible task in [running] to its highest visible foldable ancestor in [running] through `partOf`
 * (matching Web `trayTaskRoots`), with cycle protection so cyclic tasks stay visible.
 *
 * Tasks in [TriageStatus.UsageLimit] render as non-expandable `TrayUsageLimitRow` controls with their own
 * Continue action, so they never absorb subtasks and are never absorbed into a parent row.
 */
internal fun runningTrayTaskRoots(
    running: List<RunningEntry>,
    allTodos: List<Todo>,
): Map<String, String> {
    val roots = LinkedHashMap<String, String>()
    val runningTasksById = HashMap<String, RunningEntry.Task>()
    for (entry in running) {
        if (entry is RunningEntry.Task) {
            roots[entry.todo.id] = entry.todo.id
            runningTasksById[entry.todo.id] = entry
        }
    }
    if (roots.size < 2) return roots
    val foldableRoots = roots.keys.filterTo(HashSet()) { id ->
        runningTasksById[id]?.status != TriageStatus.UsageLimit
    }
    val parents = HashMap<String, String?>()
    for (entry in running) {
        if (entry is RunningEntry.Task) parents[entry.todo.id] = entry.todo.partOf?.trim()?.takeIf(String::isNotEmpty)
    }
    for (todo in allTodos) {
        parents[todo.id] = todo.partOf?.trim()?.takeIf(String::isNotEmpty)
    }
    for (id in roots.keys.toList()) {
        if (id !in foldableRoots) continue
        val path = mutableListOf(id)
        var root = id
        var parent = parents[id]
        while (parent != null) {
            val cycle = path.indexOf(parent)
            if (cycle >= 0) {
                root = if (cycle == 0) id else path.subList(cycle, path.size).firstOrNull { it in foldableRoots } ?: root
                break
            }
            path += parent
            if (parent in foldableRoots) root = parent
            parent = parents[parent]
        }
        roots[id] = root
    }
    return roots
}

/**
 * Resolves display folding roots for [running] when the hub supplied server-computed [trayRoots]:
 * strictly honors each task's server `root` whenever that root is a foldable row in [running];
 * falls back to self when the root is shelved, absent, or a non-expandable `UsageLimit` row so
 * no active subtask is ever hidden from the list.
 */
internal fun resolveServerDisplayRoots(
    running: List<RunningEntry>,
    trayRoots: Map<String, String>,
): Map<String, String> {
    val foldableRunningIds = HashSet<String>()
    val taskEntries = ArrayList<RunningEntry.Task>()
    for (entry in running) {
        if (entry is RunningEntry.Task) {
            taskEntries += entry
            if (entry.status != TriageStatus.UsageLimit) {
                foldableRunningIds += entry.todo.id
            }
        }
    }
    val out = LinkedHashMap<String, String>(taskEntries.size)
    for (entry in taskEntries) {
        val id = entry.todo.id
        if (entry.status == TriageStatus.UsageLimit) {
            out[id] = id
        } else {
            val serverRoot = trayRoots[id]
            out[id] = if (serverRoot != null && serverRoot in foldableRunningIds) serverRoot else id
        }
    }
    return out
}

/**
 * Unified In progress tray projection shared by the entry capsule count, tray header count, and list rows.
 *
 * When [serverCount] is non-null (hub published `tray.entries.running.n`, #25810), [count] returns the
 * hub-computed number directly so Android matches Web without drift; on older hubs ([serverCount] == null),
 * [count] gracefully falls back to the rendered top-level active + queued rows (`active.size + queued.size`).
 */
internal data class RunningTrayProjection(
    val active: List<RunningEntry>,
    val queued: List<QueuedRunningTask>,
    val notStarted: List<RunningEntry.Task>,
    val roots: Map<String, String>,
    val rowSteps: Map<String, RowSteps>,
    val serverCount: Int? = null,
) {
    /** Entry capsule and tray header count: hub `tray.entries.running.n` when present, else local top-level rows. */
    val count: Int get() = serverCount ?: (active.size + queued.size)
    val hasVisibleRows: Boolean get() = active.isNotEmpty() || queued.isNotEmpty() || notStarted.isNotEmpty()
}

private fun hasActiveSubtree(
    foldedChildIds: List<String>,
    steps: List<RowSubtaskStep>,
    activeIds: Set<String>,
): Boolean = foldedChildIds.any { it in activeIds } ||
    steps.any { it.state == RowStepState.Working || it.state == RowStepState.NeedsYou || it.state == RowStepState.Open }

private fun hasQueuedSubtree(
    foldedChildIds: List<String>,
    steps: List<RowSubtaskStep>,
    queuedById: Map<String, QueuedRunningTask>,
): Boolean = foldedChildIds.any { it in queuedById } ||
    steps.any { it.state == RowStepState.Queued }

internal fun buildRunningTrayProjection(
    running: List<RunningEntry>,
    shelved: List<RunningEntry> = emptyList(),
    allTodos: List<Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long = System.currentTimeMillis(),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    plans: Collection<TaskPlan> = emptyList(),
    serverRunningCount: Int? = null,
    trayRoots: Map<String, String>? = null,
    uncountedKeys: Set<String> = emptySet(),
): RunningTrayProjection {
    if (running.isEmpty()) {
        return RunningTrayProjection(
            active = emptyList(),
            queued = emptyList(),
            notStarted = emptyList(),
            roots = emptyMap(),
            rowSteps = emptyMap(),
            serverCount = serverRunningCount,
        )
    }
    val roots = if (trayRoots != null) {
        resolveServerDisplayRoots(running, trayRoots)
    } else {
        runningTrayTaskRoots(running, allTodos)
    }
    val rowSteps = buildRowSteps(
        running = running,
        shelved = shelved,
        allTodos = allTodos,
        lookup = lookup,
        now = now,
        pendingCards = pendingCards,
        plans = plans,
        roots = roots,
    )
    val rawDetails = partitionRunningDetails(
        running = running,
        allTodos = allTodos,
        lookup = lookup,
        now = now,
        pendingCards = pendingCards,
        plans = plans,
    )
    // When the hub tray explicitly marks a resting NotStarted task as `uncounted: true` (e.g. an untouched personal
    // task carrying an origin), place it into `notStarted` so it folds neatly unless promoted by active/queued subtasks.
    val details = if (uncountedKeys.isEmpty()) {
        rawDetails
    } else {
        val keptActive = mutableListOf<RunningEntry>()
        val extraNotStarted = mutableListOf<RunningEntry.Task>()
        for (entry in rawDetails.active) {
            val foldUncounted = entry is RunningEntry.Task &&
                entry.key in uncountedKeys &&
                entry.status == TriageStatus.NotStarted &&
                entry.activity == null &&
                !entry.waiting &&
                !entry.supervisorReview &&
                !entry.supervisorHandling
            if (foldUncounted) {
                extraNotStarted += entry as RunningEntry.Task
            } else {
                keptActive += entry
            }
        }
        if (extraNotStarted.isEmpty()) {
            rawDetails
        } else {
            val extraSet = extraNotStarted.mapTo(HashSet()) { it.key }
            val mergedNotStarted = running.filterIsInstance<RunningEntry.Task>().filter { task ->
                task.key in extraSet || rawDetails.notStarted.any { it.key == task.key }
            }
            rawDetails.copy(active = keptActive, notStarted = mergedNotStarted)
        }
    }

    val activeIds = details.active.mapNotNullTo(HashSet()) { (it as? RunningEntry.Task)?.todo?.id }
    val queuedById = details.queued.associateBy { it.entry.todo.id }
    val notStartedById = details.notStarted.associateBy { it.todo.id }
    val foldedChildrenByRoot = HashMap<String, MutableList<String>>()
    for (entry in running) {
        if (entry !is RunningEntry.Task) continue
        val rootId = roots[entry.todo.id] ?: entry.todo.id
        if (rootId != entry.todo.id) {
            foldedChildrenByRoot.getOrPut(rootId) { mutableListOf() }.add(entry.todo.id)
        }
    }

    val promotedToActiveIds = LinkedHashSet<String>()
    val promotedToQueued = LinkedHashMap<String, QueuedRunningTask>()

    for (queuedTask in details.queued) {
        val id = queuedTask.entry.todo.id
        if (roots[id] != id) continue
        val folded = foldedChildrenByRoot[id].orEmpty()
        val steps = rowSteps[id]?.steps.orEmpty()
        if (hasActiveSubtree(folded, steps, activeIds)) {
            promotedToActiveIds += id
        }
    }
    for (notStartedTask in details.notStarted) {
        val id = notStartedTask.todo.id
        if (roots[id] != id) continue
        val folded = foldedChildrenByRoot[id].orEmpty()
        val steps = rowSteps[id]?.steps.orEmpty()
        when {
            hasActiveSubtree(folded, steps, activeIds) -> promotedToActiveIds += id
            hasQueuedSubtree(folded, steps, queuedById) -> {
                val waitingTitles = LinkedHashSet<String>()
                for (childId in folded) {
                    queuedById[childId]?.waitingOnTitles?.let { waitingTitles += it }
                }
                for (step in steps) {
                    if (step.state == RowStepState.Queued) waitingTitles += step.waitingOnTitles
                }
                promotedToQueued[id] = QueuedRunningTask(
                    entry = notStartedTask,
                    waitingOnTitles = waitingTitles.toList(),
                )
            }
        }
    }

    val visibleActive = mutableListOf<RunningEntry>()
    val emittedActiveTaskIds = HashSet<String>()
    for (entry in details.active) {
        if (entry !is RunningEntry.Task) {
            visibleActive += entry
            continue
        }
        val id = entry.todo.id
        val rootId = roots[id] ?: id
        if (rootId == id) {
            if (emittedActiveTaskIds.add(id)) visibleActive += entry
        } else if (rootId in promotedToActiveIds && emittedActiveTaskIds.add(rootId)) {
            val rootEntry = queuedById[rootId]?.entry ?: notStartedById[rootId]
            if (rootEntry != null) visibleActive += rootEntry
        }
    }
    for (rootId in promotedToActiveIds) {
        if (emittedActiveTaskIds.add(rootId)) {
            val rootEntry = queuedById[rootId]?.entry ?: notStartedById[rootId]
            if (rootEntry != null) visibleActive += rootEntry
        }
    }

    val visibleQueued = mutableListOf<QueuedRunningTask>()
    val emittedQueuedIds = HashSet<String>()
    for (queuedTask in details.queued) {
        val id = queuedTask.entry.todo.id
        val rootId = roots[id] ?: id
        if (rootId == id) {
            if (id !in promotedToActiveIds && emittedQueuedIds.add(id)) {
                val waitingTitles = if (queuedTask.waitingOnTitles.isNotEmpty()) {
                    queuedTask.waitingOnTitles
                } else {
                    val aggregated = LinkedHashSet<String>()
                    for (childId in foldedChildrenByRoot[id].orEmpty()) {
                        queuedById[childId]?.waitingOnTitles?.let { aggregated += it }
                    }
                    aggregated.toList()
                }
                visibleQueued += queuedTask.copy(waitingOnTitles = waitingTitles)
            }
        } else if (rootId in promotedToQueued && emittedQueuedIds.add(rootId)) {
            visibleQueued += promotedToQueued.getValue(rootId)
        }
    }
    for ((rootId, promoted) in promotedToQueued) {
        if (emittedQueuedIds.add(rootId)) visibleQueued += promoted
    }

    val visibleNotStarted = details.notStarted.filter { entry ->
        val id = entry.todo.id
        roots[id] == id && id !in promotedToActiveIds && id !in promotedToQueued
    }

    return RunningTrayProjection(
        active = visibleActive,
        queued = visibleQueued,
        notStarted = visibleNotStarted,
        roots = roots,
        rowSteps = rowSteps,
        serverCount = serverRunningCount,
    )
}

private fun rowStepOrder(state: RowStepState): Int = when (state) {
    RowStepState.Done -> 0
    RowStepState.Working -> 1
    RowStepState.Queued -> 2
    RowStepState.Waiting, RowStepState.NeedsYou -> 3
    RowStepState.Open -> 4
    RowStepState.NotStarted -> 5
    RowStepState.Shelved -> 6
}

private fun resolveLeadAgent(
    todo: Todo,
    lookup: (SessionKey) -> Session?,
): Pair<SessionKey?, Session?> {
    val active = todo.currentAgents
    val chosen = active.firstOrNull { lookup(it.key)?.agentState == AgentState.Working }
        ?: active.firstOrNull { lookup(it.key) != null }
        ?: active.firstOrNull()
        ?: todo.agents.lastOrNull()
        ?: return null to null
    return chosen.key to lookup(chosen.key)
}

private fun Todo.isPassiveExternalForSteps(
    restStatus: TodoRestStatus?,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
): Boolean {
    if (isDone || isCancelled) return false
    val hasExternalBlock = currentAgents.any { agent ->
        val session = lookup(agent.key) ?: return@any false
        session.work?.phase == "blocked" && session.work?.on == "external"
    }
    if (hasExternalBlock) return true
    if (restStatus != null && restStatus.isExternalPr) return true
    val isInternalHandoff = wait?.kind == TodoWaitKind.TodoHandoff &&
        view?.section != TodoListSection.CanWait &&
        unmetPrerequisiteTitles(this, byId).isNotEmpty()
    if (isInternalHandoff) return false
    if (supervision?.state == "parked" || wait != null) return true
    if (restStatus == TodoRestStatus.Parked || restStatus == TodoRestStatus.ParkedMergeReview) return true
    val v = view
    if (v != null) {
        if (v.reason == TodoReason.Parked || v.section == TodoListSection.CanWait) return true
        if (v.section == TodoListSection.Waiting && v.reason != TodoReason.Queued && v.reason != TodoReason.StepsProposed) return true
    }
    return false
}

private fun resolveSubtaskExternalWaitReason(
    todo: Todo,
    lookup: (SessionKey) -> Session?,
): String? {
    sanitizeSummaryText(todo.wait?.reason)?.let { return it }
    if (todo.supervision?.state == "parked") {
        todo.supervision?.reviews?.lastOrNull { it.verdict == "parked" }?.note?.let(::sanitizeSummaryText)?.let { return it }
    }
    return todo.currentAgents.firstNotNullOfOrNull { agent ->
        val session = lookup(agent.key) ?: return@firstNotNullOfOrNull null
        if (session.work?.phase == "blocked" && session.work?.on == "external") {
            sanitizeSummaryText(session.work?.wait ?: session.work?.line)
        } else {
            null
        }
    }
}

private fun toRowSubtaskStep(
    child: Todo,
    runningEntry: RunningEntry.Task?,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long,
    pendingCards: Map<SessionKey, List<Interaction>>,
    plans: Collection<TaskPlan>,
    shelvedIds: Set<String>,
): RowSubtaskStep {
    val done = child.isDone && !child.isCancelled
    val status = runningEntry?.status ?: child.triageStatus(lookup, now, pendingCards)
    val restStatus = child.restStatus(lookup, now, pendingCards)
    val activity = runningEntry?.activity ?: child.backgroundWork(lookup)
    val waiting = runningEntry?.waiting
        ?: (activity == null && child.activeAgents.mapNotNull { lookup(it.key) }.any { it.waitsWithoutBackground() || it.waitsInBackground })
    val working = !done && (
        activity != null ||
            runningEntry?.supervisorHandling == true ||
            (status == TriageStatus.Working && !waiting) ||
            child.currentAgents.any { agent ->
                val session = lookup(agent.key) ?: return@any false
                (session.agentState == AgentState.Working || session.starting) &&
                    !session.waitsWithoutBackground() && !session.waitsInBackground
            }
        )
    val waitingOnTitles = if (done) emptyList() else unmetPrerequisiteTitles(child, byId)
    val passiveExternal = !done && !working && child.isPassiveExternalForSteps(restStatus, byId, lookup)
    val queued = !done && !working && !passiveExternal &&
        isQueuedTodo(child, runningEntry, byId, lookup, now, pendingCards, plans)
    val needsYou = !done && !working && (status == TriageStatus.NeedsYou || child.ask != null || child.supervision?.state == "needs_user")
    val state = when {
        done -> RowStepState.Done
        working -> RowStepState.Working
        child.id in shelvedIds -> RowStepState.Shelved
        needsYou -> RowStepState.NeedsYou
        queued -> RowStepState.Queued
        passiveExternal || waiting -> RowStepState.Waiting
        child.isUndispatchedRunningTodo(status) -> RowStepState.NotStarted
        else -> RowStepState.Open
    }
    val (agentKey, leadSession) = resolveLeadAgent(child, lookup)
    val externalWaitReason = if (passiveExternal) resolveSubtaskExternalWaitReason(child, lookup) else null
    val statusText = when (state) {
        RowStepState.Done -> sanitizeSummaryText(child.doneReason)
        RowStepState.Working -> sanitizeSummaryText(child.supervision?.progress?.rowText)
            ?: sanitizeSummaryText(leadSession?.plan?.current)
            ?: sanitizeSummaryText(leadSession?.activity)
        else -> null
    }
    return RowSubtaskStep(
        todo = child,
        title = child.title.ifBlank { child.id },
        state = state,
        statusText = statusText,
        waitingOnTitles = waitingOnTitles,
        restStatus = restStatus,
        activity = activity,
        supervisorReview = runningEntry?.supervisorReview == true,
        supervisorHandling = runningEntry?.supervisorHandling == true,
        agentKey = agentKey,
        passiveExternal = passiveExternal,
        externalWaitReason = externalWaitReason,
    )
}

/**
 * Builds the expandable [RowSteps] map for each visible root task in the unified In progress list:
 * 1. Direct and nested `partOf` subtasks (excluding cancelled and off-tray 48h shelved children),
 * 2. Else the live lead Agent's checklist (`plan`),
 * 3. Plus the live lead Agent's raw activity / last reply words (`original`) kept off the collapsed row.
 */
internal fun buildRowSteps(
    running: List<RunningEntry>,
    shelved: List<RunningEntry> = emptyList(),
    allTodos: List<Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long = System.currentTimeMillis(),
    pendingCards: Map<SessionKey, List<Interaction>> = emptyMap(),
    plans: Collection<TaskPlan> = emptyList(),
    roots: Map<String, String> = runningTrayTaskRoots(running, allTodos),
): Map<String, RowSteps> {
    val byId = LinkedHashMap<String, Todo>(allTodos.size + running.size)
    for (td in allTodos) byId[td.id] = td
    val runningById = HashMap<String, RunningEntry.Task>()
    for (entry in running) {
        if (entry is RunningEntry.Task) {
            runningById[entry.todo.id] = entry
            byId.putIfAbsent(entry.todo.id, entry.todo)
        }
    }
    val shelvedIds = HashSet<String>()
    for (entry in shelved) {
        if (entry is RunningEntry.Task) {
            shelvedIds += entry.todo.id
            byId.putIfAbsent(entry.todo.id, entry.todo)
        }
    }

    val childrenOf = HashMap<String, MutableList<Todo>>()
    for (td in byId.values) {
        val parent = td.partOf?.trim()?.takeIf(String::isNotEmpty) ?: continue
        if (parent == td.id) continue
        childrenOf.getOrPut(parent) { mutableListOf() }.add(td)
    }

    val out = LinkedHashMap<String, RowSteps>()
    for ((id, root) in roots) {
        if (id != root) continue
        val todo = byId[id] ?: continue

        val visited = hashSetOf(id)
        val pending = ArrayDeque<Todo>()
        childrenOf[id]?.let { pending.addAll(it) }
        val steps = mutableListOf<RowSubtaskStep>()
        while (pending.isNotEmpty()) {
            val child = pending.removeFirst()
            val childRoot = roots[child.id]
            if (!visited.add(child.id) || (childRoot != null && childRoot != id)) continue
            childrenOf[child.id]?.let { pending.addAll(it) }
            val includeChild = childRoot == id || (
                !child.isCancelled && (
                    child.isDone ||
                        child.id !in shelvedIds &&
                        child.triage(lookup, now, pendingCards = pendingCards).section != TriageSection.Shelved
                    )
                )
            if (includeChild) {
                steps += toRowSubtaskStep(child, runningById[child.id], byId, lookup, now, pendingCards, plans, shelvedIds)
            }
        }
        // Also include any server-assigned root children not reachable through local `partOf` links (e.g. across
        // an off-window intermediate task) so hub-folded subtasks never disappear from their parent row.
        for ((childId, childRoot) in roots) {
            if (childRoot != id || childId == id) continue
            if (!visited.add(childId)) continue
            val child = byId[childId] ?: continue
            steps += toRowSubtaskStep(child, runningById[childId], byId, lookup, now, pendingCards, plans, shelvedIds)
        }
        steps.sortWith(
            compareBy<RowSubtaskStep> { rowStepOrder(it.state) }
                .thenBy { parseTime(it.todo.createdAt)?.toEpochMilli() ?: Long.MAX_VALUE }
                .thenBy { it.todo.id },
        )

        val (ownAgentKey, lead) = resolveLeadAgent(todo, lookup)
        val plan = lead?.plan
        val planItems = if (steps.isEmpty() && plan != null) {
            val current = plan.current.trim()
            if (current.isNotEmpty()) {
                val status = if (plan.total > 0 && plan.done >= plan.total) RowPlanStepStatus.Done else RowPlanStepStatus.InProgress
                listOf(RowPlanStep(text = current, status = status))
            } else {
                emptyList()
            }
        } else {
            emptyList()
        }

        val report = todo.supervision?.progress
        val reportAt = parseTime(report?.at)
        val planAt = parseTime(plan?.at)
        val reportIsCurrent = planAt == null || (reportAt != null && !reportAt.isBefore(planAt))
        val count = when {
            steps.isNotEmpty() -> RowStepCount(
                value = steps.count { it.state == RowStepState.Done },
                total = steps.size,
                source = RowStepCountSource.Subtasks,
            )
            report != null && reportIsCurrent && report.steps > 0 && report.step in 0..report.steps -> RowStepCount(
                value = report.step,
                total = report.steps,
                source = RowStepCountSource.Steps,
            )
            plan != null && plan.total > 0 && plan.done in 0..plan.total -> RowStepCount(
                value = plan.done,
                total = plan.total,
                source = RowStepCountSource.Checklist,
            )
            else -> null
        }

        val settled = todo.isDone || todo.isCancelled
        val rawOriginal = if (settled) {
            null
        } else {
            val activityOrReply = sanitizeOriginalText(lead?.activity) ?: sanitizeOriginalText(lead?.lastText)
            val reportOriginal = report?.takeIf { reportIsCurrent && it.line.isNotBlank() }?.reportText
                ?.takeIf { it.trim() != report.line.trim() }
                ?.let(::sanitizeOriginalText)
            val candidate = activityOrReply ?: reportOriginal
            if (candidate != null && planItems.any { it.status == RowPlanStepStatus.InProgress && it.text == candidate }) {
                null
            } else {
                candidate
            }
        }

        val fallbackSubtaskStep = steps.firstOrNull { it.state == RowStepState.Working && it.agentKey != null }
            ?: steps.firstOrNull { it.agentKey != null }
        val primaryAgentKey = ownAgentKey ?: fallbackSubtaskStep?.agentKey
        val primaryAgentSession = primaryAgentKey?.let(lookup)
        val primaryAgentLabel = primaryAgentSession?.displayTitle?.trim()?.takeIf(String::isNotEmpty)
            ?: todo.currentAgents.firstOrNull { it.key == primaryAgentKey }?.title?.trim()?.takeIf(String::isNotEmpty)
            ?: fallbackSubtaskStep?.todo?.currentAgents?.firstOrNull { it.key == primaryAgentKey }?.title?.trim()?.takeIf(String::isNotEmpty)

        val activeSubtaskTitle = steps.firstOrNull { it.state == RowStepState.Working }
            ?.title?.let(::sanitizeSummaryText)

        out[id] = RowSteps(
            steps = steps,
            planItems = planItems,
            original = rawOriginal,
            count = count,
            primaryAgentKey = primaryAgentKey,
            primaryAgentLabel = primaryAgentLabel,
            activeSubtaskTitle = activeSubtaskTitle,
        )
    }
    return out
}

@Composable
internal fun formatRowStepCount(count: RowStepCount): String = when (count.source) {
    RowStepCountSource.Subtasks -> stringResource(R.string.chat_tray_progress_subtasks, count.value, count.total)
    RowStepCountSource.Steps -> stringResource(R.string.chat_tray_progress_steps, count.value, count.total)
    RowStepCountSource.Checklist -> stringResource(R.string.chat_tray_progress_done, count.value, count.total)
}

@Composable
private fun formatExternalWait(wait: TodoWait?, reason: String?): String {
    val cleanReason = sanitizeSummaryText(reason)
    val cleanWait = wait?.let { w ->
        val sanitized = sanitizeWaitForSummary(w)
        if (sanitized.reason == null && cleanReason != null) sanitized.copy(reason = cleanReason) else sanitized
    }
    return when {
        cleanWait != null -> naturalWaitSummary(cleanWait, Instant.now())
        !cleanReason.isNullOrBlank() -> cleanReason
        else -> stringResource(R.string.chat_tray_overview_external_wait)
    }
}

@Composable
private fun formatPrRestStatus(status: TodoRestStatus): String = when (status) {
    TodoRestStatus.PrConflicts -> stringResource(R.string.chat_tray_overview_pr_conflicts)
    TodoRestStatus.PrChangesRequested -> stringResource(R.string.chat_tray_overview_pr_changes_requested)
    TodoRestStatus.PrChecksFailed -> stringResource(R.string.chat_tray_overview_pr_checks_failed)
    TodoRestStatus.PrInReview -> stringResource(R.string.chat_tray_overview_pr_in_review)
    TodoRestStatus.PrChecksPending -> stringResource(R.string.chat_tray_overview_pr_checks_pending)
    TodoRestStatus.PrWaitingMerge -> stringResource(R.string.chat_tray_overview_pr_waiting_merge)
    else -> stringResource(R.string.chat_tray_overview_external_wait)
}

@Composable
internal fun formatRowStepStatus(step: RowSubtaskStep): String {
    val restStatus = step.restStatus
    return when {
        step.state == RowStepState.Done -> stringResource(R.string.chat_tray_done)
        step.todo.isCancelled -> stringResource(R.string.chat_tray_cancelled)
        step.activity != null -> trayBackgroundLine(step.activity) ?: stringResource(R.string.chat_tray_working)
        step.supervisorHandling -> stringResource(R.string.chat_tray_supervisor_handling)
        step.supervisorReview -> stringResource(R.string.chat_tray_supervisor_review)
        step.state == RowStepState.Working -> stringResource(R.string.chat_tray_working)
        step.state == RowStepState.NeedsYou -> stringResource(R.string.chat_tray_entry_needs_you)
        step.state == RowStepState.Queued -> if (step.waitingOnTitles.isNotEmpty()) {
            stringResource(
                R.string.chat_tray_queued_after,
                step.waitingOnTitles.take(2).joinToString(stringResource(R.string.chat_tasks_list_separator)),
            )
        } else {
            stringResource(R.string.chat_tray_queued)
        }
        restStatus != null && restStatus.isExternalPr -> formatPrRestStatus(restStatus)
        step.passiveExternal || step.todo.wait != null || !step.externalWaitReason.isNullOrBlank() ||
            step.todo.supervision?.state == "parked" -> {
            val parkedNote = if (step.todo.supervision?.state == "parked") {
                step.todo.supervision?.reviews?.lastOrNull { it.verdict == "parked" }?.note?.let(::sanitizeSummaryText)
            } else {
                null
            }
            val reason = sanitizeSummaryText(step.externalWaitReason)
                ?: sanitizeSummaryText(step.todo.wait?.reason)
                ?: parkedNote
            formatExternalWait(step.todo.wait, reason)
        }
        step.state == RowStepState.Waiting -> stringResource(R.string.chat_tray_waiting)
        restStatus == TodoRestStatus.ParkedMergeReview -> stringResource(R.string.chat_tray_overview_pr_in_review)
        restStatus == TodoRestStatus.Parked -> stringResource(R.string.chat_tray_overview_external_wait)
        step.state == RowStepState.NotStarted -> stringResource(persona.core.designsystem.R.string.designsystem_core_todo_not_started)
        else -> stringResource(R.string.chat_tray_in_progress)
    }
}

@Composable
private fun planStepStatusLabel(status: RowPlanStepStatus): String = when (status) {
    RowPlanStepStatus.Done -> stringResource(R.string.chat_tray_plan_status_done)
    RowPlanStepStatus.InProgress -> stringResource(R.string.chat_tray_plan_status_in_progress)
    RowPlanStepStatus.Pending -> stringResource(R.string.chat_tray_plan_status_pending)
    RowPlanStepStatus.Skipped -> stringResource(R.string.chat_tray_plan_status_skipped)
    RowPlanStepStatus.Failed -> stringResource(R.string.chat_tray_plan_status_failed)
}

/**
 * The opened In progress row's disclosure body aligned under the title column (Web #24591 `RowStepsBody`):
 * subtasks or checklist steps, optional Original agent words (wrapped up to 3 lines with Show full text toggle),
 * and quiet small Open task + associated Agent actions.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun RowStepsBody(
    todo: Todo,
    steps: RowSteps,
    onOpenTask: (Todo) -> Unit,
    onOpenAgent: (SessionKey) -> Unit,
    modifier: Modifier = Modifier,
    leadingAvatarSlot: Boolean = false,
) {
    val planItems = if (steps.steps.isEmpty()) steps.planItems else emptyList()
    val shownOriginal = steps.original?.takeUnless { raw ->
        planItems.any { it.status == RowPlanStepStatus.InProgress && it.text == raw }
    }
    val startIndent = if (leadingAvatarSlot) {
        rowPadding + Tokens.Size.wellXS + Tokens.Space.m
    } else {
        Tokens.Space.xxl + Tokens.Space.s
    }
    Column(
        modifier = modifier
            .fillMaxWidth()
            .testTag("assistant-row-steps-${todo.id}")
            .padding(
                start = startIndent,
                end = Tokens.Space.m,
                bottom = Tokens.Space.s,
            ),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        for (step in steps.steps) {
            RowSubtaskStepRow(
                step = step,
                onOpenTask = { onOpenTask(step.todo) },
                onOpenAgent = onOpenAgent,
            )
        }
        planItems.forEachIndexed { index, planStep ->
            RowPlanStepRow(
                todoId = todo.id,
                index = index,
                step = planStep,
            )
        }
        if (!shownOriginal.isNullOrBlank()) {
            RowOriginalBlock(
                todoId = todo.id,
                text = shownOriginal,
            )
        }
        FlowRow(
            modifier = Modifier
                .fillMaxWidth()
                .padding(top = Tokens.Space.xs),
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JButton(
                text = stringResource(R.string.chat_tasks_open_task),
                onClick = { onOpenTask(todo) },
                modifier = Modifier.testTag("assistant-row-open-task-${todo.id}"),
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
            )
            val agentKey = steps.primaryAgentKey
            if (agentKey != null) {
                val agentDesc = stringResource(R.string.chat_tray_overview_open_agent_desc)
                JButton(
                    text = stringResource(R.string.chat_tray_overview_open_agent),
                    onClick = { onOpenAgent(agentKey) },
                    modifier = Modifier
                        .testTag("assistant-row-open-agent-${todo.id}")
                        .semantics { contentDescription = agentDesc },
                    kind = JButtonKind.Quiet,
                    size = JButtonSize.Small,
                )
            }
        }
    }
}

@Composable
private fun RowSubtaskStepRow(
    step: RowSubtaskStep,
    onOpenTask: () -> Unit,
    onOpenAgent: (SessionKey) -> Unit,
) {
    val palette = PersonaTheme.palette
    val done = step.state == RowStepState.Done
    val trailingStatus = formatRowStepStatus(step)
    val detailLine = step.statusText?.takeIf { it.isNotBlank() && it != trailingStatus }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = Tokens.MinTouch.android),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Row(
            modifier = Modifier
                .weight(1f)
                .heightIn(min = Tokens.MinTouch.android)
                .clip(PersonaTheme.shapes.controlShape)
                .clickable(role = Role.Button, onClick = onOpenTask)
                .testTag("assistant-row-step-${step.todo.id}")
                .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xs),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
                when (step.state) {
                    RowStepState.Done -> JIcon(PersonaIcons.done, decorative = true, size = Tokens.Size.markS, tint = palette.positive)
                    RowStepState.Working -> JSpinner(Modifier.testTag("assistant-row-step-spinner-${step.todo.id}"))
                    RowStepState.NeedsYou -> AssistantTrayMark(AssistantTrayTone.Pending)
                    RowStepState.Queued, RowStepState.Waiting -> JIcon(
                        PersonaIcons.backgroundWaiting,
                        decorative = true,
                        size = Tokens.Size.markS,
                        tint = palette.ink3,
                    )
                    else -> AssistantTrayMark(null)
                }
            }
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                Text(
                    text = step.title,
                    style = PersonaTheme.type.caption.copy(
                        fontWeight = if (step.state == RowStepState.Working) FontWeight.Medium else FontWeight.Normal,
                        textDecoration = if (done) TextDecoration.LineThrough else TextDecoration.None,
                    ),
                    color = if (done) palette.ink3 else palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (detailLine != null) {
                    Text(
                        text = detailLine,
                        style = PersonaTheme.type.micro,
                        color = palette.ink2,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            if (trailingStatus.isNotBlank()) {
                Text(
                    text = trailingStatus,
                    style = PersonaTheme.type.micro,
                    color = palette.ink3,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        val agentKey = step.agentKey
        if (agentKey != null) {
            JIconButton(
                icon = PersonaIcons.agentChat,
                contentDescription = stringResource(R.string.chat_tray_subtask_open_agent, step.title),
                onClick = { onOpenAgent(agentKey) },
                modifier = Modifier.testTag("assistant-row-step-agent-${step.todo.id}"),
                raised = false,
                tint = palette.ink2,
            )
        }
    }
}

@Composable
private fun RowPlanStepRow(
    todoId: String,
    index: Int,
    step: RowPlanStep,
) {
    val palette = PersonaTheme.palette
    val statusLabel = planStepStatusLabel(step.status)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("assistant-row-plan-step-$todoId-$index")
            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
            when (step.status) {
                RowPlanStepStatus.Done -> JIcon(PersonaIcons.done, contentDescription = statusLabel, size = Tokens.Size.markS, tint = palette.positive)
                RowPlanStepStatus.InProgress -> JSpinner(Modifier.semantics { contentDescription = statusLabel })
                RowPlanStepStatus.Failed -> JIcon(PersonaIcons.error, contentDescription = statusLabel, size = Tokens.Size.markS, tint = palette.danger.dot)
                RowPlanStepStatus.Skipped -> JIcon(PersonaIcons.close, contentDescription = statusLabel, size = Tokens.Size.markXS, tint = palette.ink3)
                RowPlanStepStatus.Pending -> AssistantTrayMark(null, Modifier.semantics { contentDescription = statusLabel })
            }
        }
        Text(
            text = step.text,
            modifier = Modifier.weight(1f),
            style = PersonaTheme.type.caption.copy(
                fontWeight = if (step.status == RowPlanStepStatus.InProgress || step.status == RowPlanStepStatus.Failed) {
                    FontWeight.Medium
                } else {
                    FontWeight.Normal
                },
                textDecoration = if (step.status == RowPlanStepStatus.Done || step.status == RowPlanStepStatus.Skipped) {
                    TextDecoration.LineThrough
                } else {
                    TextDecoration.None
                },
            ),
            color = when (step.status) {
                RowPlanStepStatus.InProgress -> palette.ink
                RowPlanStepStatus.Failed -> palette.danger.text
                RowPlanStepStatus.Skipped -> palette.ink3
                RowPlanStepStatus.Done, RowPlanStepStatus.Pending -> palette.ink2
            },
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        if (step.status == RowPlanStepStatus.Skipped || step.status == RowPlanStepStatus.Failed) {
            Text(
                text = statusLabel,
                style = PersonaTheme.type.micro,
                color = if (step.status == RowPlanStepStatus.Failed) palette.danger.text else palette.ink3,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun RowOriginalBlock(
    todoId: String,
    text: String,
) {
    val palette = PersonaTheme.palette
    var showFull by remember(todoId, text) { mutableStateOf(false) }
    var overflowed by remember(todoId, text) { mutableStateOf(false) }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("assistant-row-original-$todoId")
            .padding(horizontal = Tokens.Space.xs, vertical = Tokens.Space.xs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.Top,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.sm),
        ) {
            Text(
                text = stringResource(R.string.chat_tray_row_original),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
                maxLines = 1,
                softWrap = false,
            )
            Text(
                text = text,
                modifier = Modifier.weight(1f),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = if (showFull) Int.MAX_VALUE else 3,
                overflow = TextOverflow.Ellipsis,
                onTextLayout = { result ->
                    if (!showFull) overflowed = result.hasVisualOverflow
                },
            )
        }
        if (overflowed || showFull) {
            JButton(
                text = stringResource(if (showFull) R.string.chat_tray_row_show_less else R.string.chat_tray_row_show_full),
                onClick = { showFull = !showFull },
                modifier = Modifier.testTag("assistant-row-original-toggle-$todoId"),
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
            )
        }
    }
}

internal fun LazyListScope.runningNotStartedItems(
    notStarted: List<RunningEntry.Task>,
    expanded: Boolean,
    onToggle: () -> Unit,
    host: AssistantTaskHost,
    rowStepsByTodo: Map<String, RowSteps> = emptyMap(),
    expandedRowIds: Set<String> = emptySet(),
    onToggleRow: (String) -> Unit = {},
) {
    if (notStarted.isEmpty()) return
    item(key = "running:not-started-header") {
        JCollapsibleSectionHeader(
            title = stringResource(R.string.chat_tray_not_started, notStarted.size),
            open = expanded,
            onToggle = onToggle,
            modifier = Modifier.testTag("assistant-running-not-started-header"),
            toggleTestTag = "assistant-running-not-started-toggle",
            iconTestTag = "assistant-running-not-started-icon",
        )
    }
    if (expanded) {
        items(
            items = notStarted,
            key = { "running:not-started:${it.key}" },
        ) { entry ->
            val palette = PersonaTheme.palette
            val steps = rowStepsByTodo[entry.todo.id]?.takeIf { it.steps.isNotEmpty() }
            val rowOpen = steps != null && entry.todo.id in expandedRowIds
            val expandState = stringResource(
                if (rowOpen) persona.core.designsystem.R.string.designsystem_expanded
                else persona.core.designsystem.R.string.designsystem_collapsed,
            )
            Column(Modifier.fillMaxWidth()) {
                JRow(
                    title = entry.todo.title,
                    subtitle = steps?.count?.let { formatRowStepCount(it) },
                    onClick = if (steps != null) ({ onToggleRow(entry.todo.id) }) else ({ openTask(host, entry.todo) }),
                    modifier = Modifier
                        .testTag("assistant-not-started-${entry.todo.id}")
                        .then(if (steps != null) Modifier.semantics { stateDescription = expandState } else Modifier),
                    chevron = false,
                    trailing = {
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                        ) {
                            Text(
                                text = stringResource(persona.core.designsystem.R.string.designsystem_core_todo_not_started),
                                style = PersonaTheme.type.micro,
                                color = palette.ink3,
                                maxLines = 1,
                            )
                            JIcon(
                                icon = when {
                                    steps == null -> PersonaIcons.forward
                                    rowOpen -> PersonaIcons.expand
                                    else -> PersonaIcons.disclosure
                                },
                                contentDescription = null,
                                size = Tokens.Size.markS,
                                tint = palette.ink3,
                                modifier = Modifier.testTag(
                                    when {
                                        steps == null -> "assistant-not-started-forward-${entry.todo.id}"
                                        rowOpen -> "assistant-not-started-chevron-expanded-${entry.todo.id}"
                                        else -> "assistant-not-started-chevron-collapsed-${entry.todo.id}"
                                    },
                                ),
                                decorative = true,
                            )
                        }
                    },
                )
                if (rowOpen && steps != null) {
                    RowStepsBody(
                        todo = entry.todo,
                        steps = steps,
                        onOpenTask = { openTask(host, it) },
                        onOpenAgent = { host.onOpen(it) },
                    )
                }
            }
        }
    }
}
