package persona.core.domain.tasks

import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.parseTime
import java.time.Instant

/**
 * The Assistant's two entries above the composer (#3387, web `lib/assistant-entries.ts`, spec/fixtures/entries):
 * Needs you lists everything waiting on the user, In progress everything running that does not. Each thing is one row
 * in exactly one of them, Needs you first; finished things are in neither: the handed-out ones that finished in the last
 * 24 hours are under Finished ([AssistantEntries.finished], #10922), every finished one on the board. Each entry's count
 * is its rows. A task waiting only for its supervisor's review stays in In progress. A task is one row whatever its
 * agents. In the main conversation, an Agent that belongs to no task (opened by hand) has a row of its own.
 */
sealed interface NeedsYouEntry {
    val key: String

    /** A task whose agent asks something ([asks], oldest first), or that waits for the user's decision or review. */
    data class Task(val todo: Todo, val status: TriageStatus, val asks: List<Interaction>) : NeedsYouEntry {
        override val key get() = "task:${todo.id}"
    }

    /** An Agent that belongs to no task, asking something. */
    data class Agent(val session: Session, val asks: List<Interaction>) : NeedsYouEntry {
        override val key get() = "agent:${session.machineId}/${session.sessionId}"
    }

    /** A plan waiting for Start: one row whatever its task count. */
    data class Plan(val plan: TaskPlan) : NeedsYouEntry {
        override val key get() = "plan:${plan.id}"
    }

    /** A message card waiting for Send. */
    data class Message(val item: FeedItem) : NeedsYouEntry {
        override val key get() = "message:${item.id}"
    }
}

sealed interface RunningEntry {
    val key: String

    /**
     * A dispatched task not finished and not waiting on the user. [waiting]: nothing of it runs and one of its agents waits to
     * be brought back (iOS `TaskState.waiting`), by what it waits on or by background work that only waits.
     * [hasAgentsElsewhere]: some current Agents have another listed task as their request home.
     * [supervisorReview]: it is here because its supervisor's review is under way, and its row says so.
     */
    data class Task(val todo: Todo, val status: TriageStatus, val activity: BackgroundWork? = null, val waiting: Boolean = false,
                    val hasAgentsElsewhere: Boolean = false, val supervisorReview: Boolean = false,
                    val supervisorHandling: Boolean = false) : RunningEntry {
        override val key get() = "task:${todo.id}"
    }

    /** A working Agent that belongs to no task. [waiting]: it works only because its background work waits (iOS `DockAgent.backgroundWaiting`). */
    data class Agent(val session: Session, val activity: BackgroundWork? = session.backgroundWork(),
                     val waiting: Boolean = activity == null && session.waitsInBackground) : RunningEntry {
        override val key get() = "agent:${session.machineId}/${session.sessionId}"
    }
}

/**
 * A task the conversation handed out that finished in the last 24 hours: a row of the Finished entry (#10922, web
 * `FinishedItem`). [fresh]: the owner has not opened it since it finished (the To-dos page's Just finished), so it is
 * drawn as new; seeing it changes only that. [at]: when it finished, epoch ms ([finishedAt]).
 */
data class FinishedEntry(val todo: Todo, val status: TriageStatus, val fresh: Boolean, val at: Long) {
    val key get() = "task:${todo.id}"
}

/**
 * [shelved]: open tasks with no progress for 48 hours and nothing running, folded under In progress and not counted.
 * [finished]: handed-out tasks that finished in the last 24 hours ([JUST_DONE_MS], the To-dos page's Just finished
 * window), seen or not, newest finished first and the same moment by id: the Finished entry (#10922). How a task ended is
 * told there, not by a card in the chat (#8237). Not open work: its count is its rows, and opening one marks it seen
 * without taking it out. Until #10922 only the unseen ones were listed, as a group under In progress that went as soon
 * as one was opened.
 */
data class AssistantEntries(
    val needsYou: List<NeedsYouEntry>,
    val running: List<RunningEntry>,
    val shelved: List<RunningEntry>,
    val finished: List<FinishedEntry> = emptyList(),
    val parked: List<RunningEntry> = emptyList(),
    val runningCount: Int = running.size,
    /** Parked's count: its top-level rows, a parked task's folded `part_of` descendants not counted again
     *  ([groupParkedTasks], the web's `parkedTaskRoots`). */
    val parkedCount: Int = parked.size,
    /** Each running or shelved task's top-level In progress root id (`part_of` grouping or hub tray `root`, #25810). */
    val runningRoots: Map<String, String> = emptyMap(),
)

/** The one-hour interval used by earlier Android clients to escalate supervisor reviews. */
const val REVIEW_OVERDUE_MS = 60 * 60 * 1000L

/** A supervisor-first delivery hold or an open automatic review belongs to the supervisor at any age. */
@Suppress("UNUSED_PARAMETER")
fun Todo.supervisorReviewing(now: Long): Boolean =
    hold?.unblock == HoldUnblock.Supervisor || (!isDone && supervision?.state == "pending_review")

/** Whether the open task asks the owner to make a decision or verify the result. */
@Suppress("UNUSED_PARAMETER")
fun Todo.awaitsDecision(now: Long): Boolean {
    if (isDone) return false
    return openAsk != null || supervision?.state == "needs_user" || supervision?.state == "user_check"
}

/** Nothing of the task runs or asks (the web's `awaitsReview` statuses). */
private val RESTING = setOf(TriageStatus.FollowUp, TriageStatus.Unread, TriageStatus.NotStarted)

/** The review a decision belongs to (web `decisionRound`): the latest review's time, else the hub's, else the ask's. */
internal fun Todo.decisionRound(): Instant? =
    listOf(supervision?.reviews?.lastOrNull()?.at, decisionReview?.reviewAt, ask?.askedAt)
        .firstOrNull { !it.isNullOrBlank() }?.let(::parseTime)

/** The owner chose Don't handle for this decision's current review (#4874): the main chat no longer waits on them for it.
 *  A new review is a new round and shows it again. */
fun Todo.decisionDismissed(): Boolean {
    val review = decisionReview ?: return false
    if (review.dismissalId.isNullOrBlank()) return false
    val at = parseTime(review.reviewAt) ?: return false
    return at == decisionRound()
}

/**
 * Whether [entry] is an untouched personal open to-do (no active agent, origin, supervision, plan, wait, PR,
 * check, or unmet prerequisites) folded under Not started and excluded from the In progress badge count,
 * matching Web `isNotStartedPersonalTask`.
 */
fun isNotStartedPersonalTask(
    entry: RunningEntry.Task,
    byId: Map<String, Todo>,
    plans: Collection<TaskPlan> = emptyList(),
): Boolean {
    val todo = byId[entry.todo.id] ?: entry.todo
    if (entry.status != TriageStatus.NotStarted || entry.activity != null || entry.waiting ||
        entry.supervisorReview || entry.supervisorHandling
    ) return false
    if (todo.isDone || todo.isCancelled || todo.kind == "concern") return false
    if (todo.agents.isNotEmpty() || todo.supervision != null || !todo.origin.isNullOrBlank() ||
        !todo.planId.isNullOrBlank() || !todo.startError.isNullOrBlank()
    ) return false
    if (todo.view != null && todo.view?.reason != TodoReason.Rest) return false
    if (todo.wait != null || todo.check != null || todo.orphaned != null || todo.prStatus != null || !todo.otherPrs.isNullOrEmpty()) return false
    if (unmetPrerequisiteIds(todo, byId).isNotEmpty()) return false
    if (plans.any { plan -> (plan.state == "open" || plan.state == "started") && plan.tasks.any { it.todoId == todo.id } }) {
        return false
    }
    return true
}

private fun Todo.hasLiveAgentWork(lookup: (SessionKey) -> Session?): Boolean =
    activeAgents.any { agent ->
        val session = lookup(agent.key) ?: return@any false
        session.agentState == AgentState.Working || session.starting ||
            session.waitsInBackground || session.waitsWithoutBackground()
    }

/**
 * Whether an open non-reviewing task belongs in the dedicated Parked bucket instead of In progress
 * (aligned with Web `assistant-entries.ts` & `todo-triage.ts`):
 * - Server-projected `todo.wait` (excluding internal prerequisite `todo_handoff` holds that remain Queued),
 * - Fresh open non-draft PR merge waits (`placed.section == TriageSection.Pr`), or
 * - Explicit supervision parks (`supervision.state == "parked"`) with no live active agent work.
 */
private fun isParkedAssistantTodo(
    todo: Todo,
    status: TriageStatus,
    placed: Triage,
    byId: Map<String, Todo>,
    lookup: (SessionKey) -> Session?,
    now: Long,
    pendingCards: Map<SessionKey, List<Interaction>>,
): Boolean {
    if (todo.isDone || todo.isCancelled) return false
    if (todo.reviewState == "pending_review") return false
    val restStatus = todo.restStatus(lookup, now, pendingCards)
    if (isInternalPrerequisiteHold(todo, byId, restStatus)) return false
    if (todo.wait != null) return true
    if (placed.section == TriageSection.Pr) return true
    if (todo.supervision?.state == "parked" &&
        status != TriageStatus.Working && status != TriageStatus.Waiting &&
        !todo.hasLiveAgentWork(lookup)
    ) return true
    return false
}

/**
 * The open ancestor of [todo] (through `partOf`, cycle-safe) that is filed under Parked ([parkedIds]), or null.
 * A closed ancestor ends the walk, as [resolveTopLevelOpenRoot] does.
 */
internal fun parkedAncestorId(todo: Todo, byId: Map<String, Todo>, parkedIds: Set<String>): String? {
    if (parkedIds.isEmpty()) return null
    val seen = hashSetOf(todo.id)
    var parentId = todo.partOf?.trim()?.takeIf(String::isNotEmpty)
    while (parentId != null && seen.add(parentId)) {
        val parent = byId[parentId] ?: return null
        if (parent.isDone || parent.isCancelled) return null
        if (parent.id in parkedIds) return parent.id
        parentId = parent.partOf?.trim()?.takeIf(String::isNotEmpty)
    }
    return null
}

/** Something of the open task runs: its status says so, or a current Agent works, starts or waits on its own work. */
private fun Todo.runsLive(status: TriageStatus, lookup: (SessionKey) -> Session?): Boolean =
    !isDone && !isCancelled && (status == TriageStatus.Working || status == TriageStatus.Waiting ||
        backgroundWork(lookup) != null || hasLiveAgentWork(lookup))

/** The web's `todoRank` (what the user must act on first), on the triage status and its display state. */
private fun Todo.entryRank(status: TriageStatus): Int {
    if (waitsForOwner()) return 0
    if (kind != "concern" && !isDone && acceptanceStands && (status in RESTING || status == TriageStatus.UsageLimit)) return 80
    val reviewRequired = supervision?.state == "pending_review" || openAsk != null || (kind != "concern" && delivery?.state == "live")
    if (reviewRequired && status in RESTING) return 20
    return when (status) {
        TriageStatus.NeedsYou -> 0
        TriageStatus.Interrupted -> 10
        TriageStatus.UsageLimit -> 15
        TriageStatus.Failed -> 30
        TriageStatus.Working -> 40
        TriageStatus.Waiting -> 45
        TriageStatus.NotStarted -> 50
        TriageStatus.Unread -> 60
        TriageStatus.FollowUp -> 70
        TriageStatus.Done -> 80
    }
}

fun assistantEntries(
    conversation: String, main: String?, todos: List<Todo>, sessions: List<Session>, interactions: List<Interaction>,
    plans: Collection<TaskPlan>, feed: List<FeedItem>, now: Long, restored: Map<String, Long> = emptyMap(),
    hierarchy: Boolean = false,
): AssistantEntries {
    val isMain = !main.isNullOrBlank() && main == conversation
    val bySession = persona.core.domain.sort.foldedSessions(sessions, hierarchy).associateBy { GroupKeys.rawKey(it.key) }
    val lookup = { key: SessionKey -> bySession[GroupKeys.rawKey(key)] }
    val pendingCards = indexPendingCards(interactions)
    val asksOf = interactions.ownerPendingCards()
        .sortedWith(compareBy<Interaction> { parseTime(it.createdAt) ?: Instant.MIN }.thenBy { it.id })
        .groupBy { GroupKeys.rawKey(it.homeKey) }
    val time = { at: String? -> parseTime(at) ?: Instant.MIN }

    val asking = mutableListOf<NeedsYouEntry>()
    val deciding = mutableListOf<Pair<NeedsYouEntry.Task, Int>>()
    val open = mutableListOf<Pair<RunningEntry.Task, Int>>()
    val parked = mutableListOf<RunningEntry.Task>()
    // open tasks with nothing of them at work, for the fold below: a parked task's subtree stays with it
    val idle = mutableSetOf<String>()
    val shelved = mutableListOf<RunningEntry.Task>()
    val finished = mutableListOf<FinishedEntry>()
    val folded = mutableSetOf<SessionKey>()
    val byTodo = todos.associateBy { it.id }
    // failed starts whose work finished in a related to-do: closed, as the To-dos page has them (#3713)
    val superseded = supersededFailedStarts(todos)
    // the main conversation watches every task (docs/assistant/unified-entry.md); another one the tasks it dispatched or supervises
    val listed = todos.filter { isMain || it.origin == conversation || it.supervision?.supervisor == conversation }
    // One home per request: prefer the task the hub ties the session to, else the first current task listing it.
    // Other tasks neither repeat its cards nor wait on the user for them (web `assistantEntries`, #7531).
    val listing = mutableMapOf<SessionKey, MutableSet<String>>()
    for (todo in listed.filter { !it.isDone }) {
        for (agent in todo.activeAgents) listing.getOrPut(agent.key) { linkedSetOf() }.add(todo.id)
    }
    val homes = listing.mapValues { (key, ids) -> lookup(key)?.todo?.id?.takeIf { it in ids } ?: ids.first() }
    for (todo in listed) {
        val active = if (todo.isDone) emptyList() else todo.activeAgents
        val own = active.filter { homes[it.key] == todo.id }
        val hasAgentsElsewhere = own.size < active.size
        val allStatus = todo.triageStatus(lookup, now, pendingCards)
        val ownTodo = if (hasAgentsElsewhere) todo.copy(agents = own) else todo
        val rawStatus = if (hasAgentsElsewhere && allStatus == TriageStatus.NeedsYou) {
            when (val ownStatus = ownTodo.triageStatus(lookup, now, pendingCards)) {
                TriageStatus.NotStarted -> TriageStatus.Working
                else -> ownStatus
            }
        } else allStatus
        val status = if (rawStatus == TriageStatus.NotStarted && !todo.isDone) {
            activeSubtaskStatus(todo.id, todos, lookup, now, pendingCards) ?: rawStatus
        } else rawStatus
        val asks = own.flatMap { asksOf[GroupKeys.rawKey(it.key)].orEmpty() }
        val placed = todo.triage(lookup, now, restored[todo.id] ?: 0L, superseded = todo.id in superseded, pendingCards = pendingCards)
        val supervisorHandling = ownTodo.isSupervisorHandling(status, pendingCards)
        val bucket = when {
            todo.countsAsOpen(placed) -> TodoBucket.Open
            placed.section == TriageSection.Shelved -> TodoBucket.Shelved
            else -> TodoBucket.Closed
        }
        // a failed start carries done_at (the hub ends it), yet it is the user's to retry while its bucket says open
        val waits = if (status == TriageStatus.Failed) bucket == TodoBucket.Open
            else !todo.isDone && (status == TriageStatus.NeedsYou || status == TriageStatus.Interrupted)
        val decision = todo.awaitsDecision(now)
        val deliveryApproval = todo.hold?.unblock == HoldUnblock.User
        when {
            asks.isNotEmpty() -> asking += NeedsYouEntry.Task(todo, status, asks)
            waits || decision || deliveryApproval -> {
                // Only the review decision is hidden once dismissed (web `assistantEntries`, #8262): an Agent that asks still shows.
                val dismissed = status != TriageStatus.NeedsYou && decision && todo.decisionDismissed()
                if (deliveryApproval || !dismissed) deciding += NeedsYouEntry.Task(todo, status, asks) to todo.entryRank(status)
            }
            todo.supervisorReviewing(now) -> {
                val activity = todo.backgroundWork(lookup)
                val waiting = activity == null && todo.activeAgents.mapNotNull { lookup(it.key) }.any { it.waitsWithoutBackground() || it.waitsInBackground }
                open += RunningEntry.Task(todo, status, activity, waiting, hasAgentsElsewhere,
                    supervisorReview = status in RESTING,
                    supervisorHandling = supervisorHandling) to todo.entryRank(status)
            }
            isParkedAssistantTodo(todo, rawStatus, placed, byTodo, lookup, now, pendingCards) -> {
                parked += RunningEntry.Task(todo, status, hasAgentsElsewhere = hasAgentsElsewhere)
            }
            bucket == TodoBucket.Open -> {
                val activity = todo.backgroundWork(lookup)
                val waiting = activity == null && todo.activeAgents.mapNotNull { lookup(it.key) }.any { it.waitsWithoutBackground() || it.waitsInBackground }
                if (activity == null && !waiting && !supervisorHandling && !todo.runsLive(status, lookup)) idle += todo.id
                open += RunningEntry.Task(todo, status, activity, waiting, hasAgentsElsewhere,
                    supervisorReview = false,
                    supervisorHandling = supervisorHandling) to todo.entryRank(status)
            }
            bucket == TodoBucket.Shelved -> shelved += RunningEntry.Task(todo, status, hasAgentsElsewhere = hasAgentsElsewhere)
            else -> {
                // finished work a conversation handed out, for a day after it finished, seen or not (#10922); a failed
                // start a related to-do finished is history, not news
                val ended = todo.finishedAt(placed)
                if ((placed.section == TriageSection.JustDone || placed.section == TriageSection.Done) &&
                    status != TriageStatus.Failed && !todo.origin.isNullOrBlank() && ended > 0 && now - ended < JUST_DONE_MS) {
                    finished += FinishedEntry(todo, status, fresh = todo.showsJustFinished(placed, now), at = ended)
                }
                continue
            }
        }
        folded += active.map { it.key }
    }

    // A parked task's open subtasks wait with it: one with no Agent at work, not waiting on the user and not under its
    // supervisor's review (only plain open rows are [idle]) is filed under Parked, where it folds under that ancestor
    // ([groupParkedTasks]), instead of an In progress row that would pull the parked tree back into In progress. As soon
    // as anything in its subtree works it is In progress again.
    if (parked.isNotEmpty() && idle.isNotEmpty()) {
        val parkedIds = parked.mapTo(HashSet()) { it.todo.id }
        val childrenOf = todos.filter { !it.isDone && !it.isCancelled }
            .groupBy { it.partOf?.trim().orEmpty() }
        val liveCache = HashMap<String, Boolean>()
        fun live(td: Todo): Boolean = liveCache.getOrPut(td.id) {
            td.runsLive(td.triageStatus(lookup, now, pendingCards), lookup)
        }
        fun subtreeRuns(id: String, seen: MutableSet<String>): Boolean =
            childrenOf[id].orEmpty().any { child ->
                child.id != id && seen.add(child.id) && (live(child) || subtreeRuns(child.id, seen))
            }
        val folds = open.filter { (entry, _) ->
            val id = entry.todo.id
            id in idle && parkedAncestorId(entry.todo, byTodo, parkedIds) != null && !subtreeRuns(id, hashSetOf(id))
        }
        if (folds.isNotEmpty()) {
            open -= folds.toSet()
            parked += folds.map { (entry, _) -> RunningEntry.Task(entry.todo, entry.status, hasAgentsElsewhere = entry.hasAgentsElsewhere) }
        }
    }

    // Agents that belong to no task, the main conversation's only: asking ones wait on the user, working ones run.
    val agentsAsking = mutableListOf<NeedsYouEntry>()
    val agentsRunning = mutableListOf<RunningEntry>()
    for (session in dockAgents(conversation, main, sessions, todos, hierarchy)) {
        if (session.key in folded) continue
        if (session.agentState == AgentState.NeedsYou) agentsAsking += NeedsYouEntry.Agent(session, asksOf[GroupKeys.rawKey(session.key)].orEmpty())
        else agentsRunning += RunningEntry.Agent(session)
    }

    val firstAsk = { entry: NeedsYouEntry ->
        when (entry) {
            is NeedsYouEntry.Task -> entry.asks.firstOrNull()?.createdAt
            is NeedsYouEntry.Agent -> entry.asks.firstOrNull()?.createdAt
            else -> null
        }.let(time)
    }
    val plansWaiting = plans.filter { it.conversation == conversation && it.isPendingStart }
        .sortedWith(compareBy<TaskPlan> { time(it.createdAt) }.thenBy { it.id }).map { NeedsYouEntry.Plan(it) }
    val messages = feed.filter { it.kind == "message" && it.canSend }.map { NeedsYouEntry.Message(it) }
    val runningList = open.sortedWith(compareBy<Pair<RunningEntry.Task, Int>> { it.second }.thenByDescending { time(it.first.todo.createdAt) }).map { it.first } +
        agentsRunning
    val shelvedList = shelved.sortedByDescending { time(it.todo.createdAt) }
    val runningCount = runningList.count { entry ->
        when (entry) {
            is RunningEntry.Agent -> true
            is RunningEntry.Task -> !isNotStartedPersonalTask(entry, byTodo, plans)
        }
    }
    return AssistantEntries(
        needsYou = (asking + agentsAsking).sortedBy(firstAsk) + plansWaiting +
            deciding.sortedWith(compareBy<Pair<NeedsYouEntry.Task, Int>> { it.second }.thenByDescending { time(it.first.todo.createdAt) }).map { it.first } +
            messages,
        running = runningList,
        shelved = shelvedList,
        // newest finished first; the same moment by id, so every client lists them in one order
        finished = finished.sortedWith(compareByDescending<FinishedEntry> { it.at }.thenBy { it.todo.id }),
        parked = parked.sortedByDescending { time(it.todo.createdAt) },
        runningCount = runningCount,
        parkedCount = groupParkedTasks(parked, todos, now).size,
        runningRoots = trayTaskRoots(runningList + shelvedList, todos),
    )
}

/**
 * What a finished task did, in one line (#8237): its latest review's note, why it closed, its latest receipt's summary,
 * else its Agent's last words. Null when none of those has words.
 */
fun finishedSummary(todo: Todo, feed: List<FeedItem>, lead: Session?): String? {
    val receipt = feed.lastOrNull { it.kind == "receipt" && it.ref == todo.id && receiptState(it) != "failed" }?.field("summary")
    return listOf(todo.supervision?.latestReview?.note, todo.doneReason, receipt, lead?.lastText)
        .firstNotNullOfOrNull { it?.trim()?.takeIf(String::isNotEmpty) }
}
