package persona.core.domain.tasks

import persona.core.contracts.CoreTextFailure
import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import java.time.Duration
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.AgentState
import persona.core.contracts.FeedItem
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.canonicalMcpToolName
import persona.core.contracts.draftPlaceholder
import persona.core.contracts.generated.TodoLineArg
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.parseTime
import persona.core.contracts.stripToolResultTimestampHeaders
import persona.core.domain.lines.ApiErrorInfo
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.ToolCall
import persona.core.domain.lines.WorkItem
import persona.core.domain.sort.AgentSession
import persona.core.domain.sort.foldedSubtasks
import persona.core.domain.sort.foldRows

// Tasks dispatched from an assistant conversation (docs/assistant/unified-entry.md; iOS TasksStore / Shared/Tasks.swift, web
// lib/feed.ts): the todos that are tasks, the plans, each conversation's feed, and where those go among the chat's lines.

/** A day divider among the chat's lines: [date], and whether it is today, yesterday, or which year it is in. */
data class DayLabel(val date: LocalDate, val kind: Kind) {
    enum class Kind { Today, Yesterday, ThisYear, OtherYear }
}

/** A draft still holding a blank to fill in ([placeholder], a full-width-bracketed recipient name) is not sent. */
class DraftPlaceholderLeft(val placeholder: String) : IllegalStateException("draft still has a blank: $placeholder"), CoreTextFailure {
    override val text: CoreText get() = CoreText.of(Key.DraftPlaceholderLeft, placeholder)
    override val message: String get() = CoreText.words(text)
}

/** Where a task is, from its todo and its agents' states (docs/assistant/todos.md "State calculation rules"). */
enum class TaskState(val label: CoreText, val rank: Int) {
    NeedsYou(CoreText.of(Key.TaskNeedsYou), 0),
    /** An agent's turn was cut off by the model service (#1516): not done; "Continue" tells it to go on. */
    Interrupted(CoreText.of(Key.TaskInterrupted), 0),
    Working(CoreText.of(Key.TaskWorking), 1), NotStarted(CoreText.of(Key.TaskStarting), 1), Unread(CoreText.of(Key.TaskUnread), 2),
    Followup(CoreText.of(Key.TaskStopped), 3), Done(CoreText.of(Key.TaskDone), 4),
    /** Its agent did not start (#1077): the hub ended it with why; "Retry" starts it again (#1396). */
    Failed(CoreText.of(Key.TaskFailed), 4);

    companion object {
        /** Whether [todo] currently has an active, unsuperseded model/turn interruption, independent of whether
         *  an owner decision or agent question takes display precedence as [NeedsYou]. */
        fun isInterrupted(
            todo: Todo,
            agents: List<AgentState>,
            interrupted: Boolean = false,
            waiting: Boolean = false,
            supervisorWork: Boolean = false,
        ): Boolean =
            todo.effectiveDoneAt() == null &&
                !supervisorWork &&
                interrupted &&
                AgentState.Working !in agents &&
                !waiting &&
                todo.supervision?.state != "parked"

        /** [interrupted]: one of its agents stopped on a model API error (`Session.interrupted`). A current working or
         *  [waiting] replacement supersedes that old interruption. */
        fun of(
            todo: Todo,
            agents: List<AgentState>,
            interrupted: Boolean = false,
            waiting: Boolean = false,
            supervisorWork: Boolean = false,
            nowMs: Long = System.currentTimeMillis(),
            sessions: List<Session>? = null,
        ): TaskState {
            val lookup: ((SessionKey) -> Session?)? = sessions?.let { loaded ->
                val byKey = loaded.associateBy { session -> session.key }
                return@let { key: SessionKey -> byKey[key] }
            }
            return when {
                todo.isSupersededFailedStart() -> Done
                todo.failedToStart(lookup) -> Failed
                todo.effectiveDoneAt(lookup) != null -> Done
                AgentState.NeedsYou in agents || todo.needsOwnerAttention(agents, interrupted, waiting, supervisorWork, nowMs) -> NeedsYou
                supervisorWork -> Working
                isInterrupted(todo, agents, interrupted, waiting, supervisorWork) -> Interrupted
                AgentState.Unread in agents -> Unread
                AgentState.Working in agents -> Working
                agents.isNotEmpty() -> Followup
                todo.hasFollowUpStartDiagnostic(lookup) -> when (todo.view?.phase) {
                    persona.core.contracts.generated.TodoPhase.Working -> Working
                    persona.core.contracts.generated.TodoPhase.NeedsYou -> NeedsYou
                    else -> Followup
                }
                // A list summary names no Agents: the hub's phase says more than their absence.
                else -> when (todo.view?.phase) {
                    persona.core.contracts.generated.TodoPhase.Working -> Working
                    else -> NotStarted
                }
            }
        }

        private fun Todo.needsOwnerAttention(
            agents: List<AgentState>,
            interrupted: Boolean,
            waiting: Boolean,
            supervisorWork: Boolean,
            nowMs: Long,
        ): Boolean {
            if (isCancelled) return false
            val summary = view?.takeIf { isKnownTodoView(it) }
                ?.let { effectiveTodoView(this, it, nowMs) }
                ?.takeIf { isKnownTodoView(it) }
            if (summary != null) {
                if (summary.section != TodoListSection.NeedsYou) return false
                // The hub places unsupervised interrupted runs in NeedsYou with reason=interrupted; keep TaskState.Interrupted
                // (or Working when superseded locally) unless a child step leads the row or the row carries rolled-up asks
                // (decision, retry, run question/approval, blocked delivery, etc., per projection/view.go:995).
                val stepLed = !summary.line?.args?.get(TodoLineArg.STEP).isNullOrBlank()
                val hasViewAsks = !summary.asks.isNullOrEmpty()
                if (summary.reason == TodoReason.Interrupted && !stepLed && !hasViewAsks &&
                    (interrupted || supervisorWork || waiting || AgentState.Working in agents)
                ) {
                    return false
                }
                return true
            }
            return hasLegacyOwnerDecision()
        }

        private fun Todo.hasLegacyOwnerDecision(): Boolean {
            if (decisionDismissed()) return false
            if (isBlockedDecision) return true
            val pendingAsk = openAsk
            return reviewState == "needs_user" || pendingAsk?.outcome == "decide" || pendingAsk?.outcome == "cannot"
        }
    }
}

/** A receipt's outcome: "interrupted" (#1516) also for a "done" one from an older hub whose summary is the API error
 *  that cut the turn off; "failed"; else "done". */
fun receiptState(item: FeedItem): String = when (val st = item.field("state")) {
    "failed", "interrupted" -> st
    else -> if (ApiErrorInfo.parse(item.field("summary")) != null) "interrupted" else "done"
}

/** The task's name on its receipt (#3036): its to-do's title now, so a rename shows on every receipt as on the card and
 *  lines beside it; the receipt's own title (the name when it was written) once the to-do is gone; else null. */
fun receiptTitle(item: FeedItem, todo: Todo?): String? = todo?.title?.trim()?.ifEmpty { null } ?: item.field("title")

/** Why the model service cut the agent off (#1516), in words, and whether "Continue" can help; null when it was not.
 *  [plain]: no model service error, [reason] being the hub's own sentence, said as it is: a turn with no output at all
 *  (turn_error_kind `no_output`, or `stopped` when Persona's Stop interrupted it with its conversation, #10187). */
data class Interruption(val reason: CoreText, val canContinue: Boolean, val invalid: Boolean = false, val plain: Boolean = false) {
    companion object {
        /** The hub's own kinds for a turn with no output (#10187): its turn_error is a sentence, not an API error. */
        private val silentKinds = setOf("no_output", "stopped")

        fun of(s: Session?): Interruption? {
            if (s?.interrupted != true) return null
            val invalid = s.turnErrorKind == "unrecoverable" || s.turnErrorCode == "compaction_sealed" || ApiErrorInfo.unrecoverable(s.turnError)
            if (invalid) return Interruption(CoreText.of(Key.ApiConversationInvalid), false, invalid = true)
            if (s.turnErrorKind in silentKinds) return Interruption(CoreText.plain(s.turnError.orEmpty().trim()), true, plain = true)
            val info = ApiErrorInfo.parse(s.turnError)
            return Interruption(info?.reason ?: CoreText.of(Key.ApiFailed), info?.needsAction != true)
        }
    }
}

/** What a task's lead agent says or does now (iOS TaskNow, web taskNow; docs/assistant/unified-entry.md "Task cards", #1583). */
sealed interface TaskNow {
    val text: String

    data class Words(override val text: String) : TaskNow
    /** [since]: when the step started, while the agent works. */
    data class Step(override val text: String, val since: String?) : TaskNow

    companion object {
        /** A working agent's step (the hub sends one only when it is newer than its words) comes before its words; once it
         *  stopped, its words do, and the step only stands in for words it never said. Null when it said and did nothing. */
        fun of(lead: Session?, working: Boolean): TaskNow? {
            val words = lead?.lastText?.trim().orEmpty()
            val step = lead?.activity?.trim().orEmpty()
            return when {
                step.isNotEmpty() && (working || words.isEmpty()) -> Step(step, if (working) lead?.activityAt else null)
                words.isNotEmpty() -> Words(words)
                else -> null
            }
        }

        /** What each of an agent's running subagents is for: shown under its own progress, never instead of it. */
        fun subagents(s: Session?): List<CoreText> = s?.subagents.orEmpty().filter { it.running }.map {
            (it.description?.trim()?.takeIf(String::isNotEmpty) ?: it.type.takeIf(String::isNotEmpty))?.let(CoreText::plain)
                ?: CoreText.of(Key.Subtask)
        }
    }
}

/**
 * A reminder or an event the assistant added on the phone, read from its tool call (iOS `QuickResult`): a result whose
 * `id` is missing or empty draws no card at all, as on iOS.
 *
 * [itemId] is the id of the item the phone made, which Undo deletes. The phone's calendar ids are numbers, so a result
 * whose id is not one (an iPhone's event or reminder) still draws its card, without an Undo button.
 *
 * [sourceDeviceName] and [sourceDevicePlatform] are the hub-attested phone that created it, when known. Older results
 * leave both null and make no source claim.
 */
data class QuickResult(
    val reminder: Boolean, val callId: String, val itemId: Long?, val title: String, val time: String?, val place: String?,
    val sourceDeviceName: String? = null, val sourceDevicePlatform: String? = null,
) {
    companion object {
        fun of(call: ToolCall): QuickResult? {
            val short = canonicalMcpToolName(call.name).substringAfterLast("__")
            val reminder = when (short) {
                "phone_reminders_create" -> true
                "phone_calendar_create_event" -> false
                else -> return null
            }
            val result = call.result?.item ?: return null
            if (result.isError == true) return null
            val o = runCatching {
                JsonCodec.parseToJsonElement(stripToolResultTimestampHeaders(result.text.orEmpty())) as? JsonObject
            }.getOrNull() ?: return null
            fun s(k: String) = (o[k] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
            fun nonBlank(k: String) = s(k)?.trim()?.takeIf { it.isNotEmpty() }
            // No card without an id (iOS QuickResult.init), so an old or broken result says nothing it cannot back.
            val id = s("id")?.trim()?.takeIf { it.isNotEmpty() } ?: return null
            return QuickResult(reminder, call.use.id, id.toLongOrNull()?.takeIf { it > 0 },
                s("title").orEmpty(), s(if (reminder) "due" else "start"), s(if (reminder) "list" else "calendar"),
                nonBlank("source_device_name"), nonBlank("source_device_platform"))
        }
    }
}

/**
 * Undo on a quick result (iOS `TasksStore.undone`): [Added] when the phone still has the item, [Undoing] while the
 * delete runs, [Undone] once it is off the phone. A failure goes back to [Added].
 */
enum class QuickResultUndo { Added, Undoing, Undone }

/** What the assistant's conversation adds to the transcript's lines, drawn by the chat's host. */
sealed interface AssistantExtra {
    data class Feed(val item: FeedItem) : AssistantExtra
    data class Quick(val result: QuickResult) : AssistantExtra
    data class Day(val date: LocalDate) : AssistantExtra
}

object AssistantLines {
    /** Keeps one copy of each item, oldest first. */
    fun merge(list: List<FeedItem>, items: List<FeedItem>): List<FeedItem> {
        val have = list.associateBy { it.id }
        // One it has whose body changed (a message card sent) takes the new body.
        val changed = items.filter { have[it.id]?.let { old -> old.body != it.body } == true }.associateBy { it.id }
        val fresh = items.filter { it.id !in have }
        if (fresh.isEmpty() && changed.isEmpty()) return list
        val kept = if (changed.isEmpty()) list else list.map { changed[it.id] ?: it }
        if (fresh.isEmpty()) return kept
        return (kept + fresh).sortedWith(compareBy<FeedItem>({ time(it.at) ?: Instant.EPOCH }, { it.id }))
    }

    /**
     * The chat's lines (in reading order) with the feed among them — each item at the end of the exchange it happened
     * in, before the first message sent after it — each turn's quick results after its work line, and a day line over
     * the first line of each day. While older transcript pages remain unloaded, [earliest] (the oldest loaded item's
     * time, matching web `displayLines` `from`) holds back older feed items and their day lines until those pages load.
     */
    fun lines(
        lines: List<ChatLine>,
        feed: List<FeedItem>,
        zone: ZoneId = ZoneId.systemDefault(),
        earliest: Instant? = null,
    ): List<ChatLine> {
        val visible = if (earliest == null) feed else feed.filter { time(it.at)?.isBefore(earliest) != true }
        val out = ArrayList<ChatLine>(lines.size + visible.size)
        var next = 0
        var pending = emptyList<ChatLine>()
        fun flush() { out += pending; pending = emptyList() }
        for (line in lines) {
            if (line is ChatLine.Step || line is ChatLine.End) { out += line; continue }
            flush()
            val at = inputTime(line)
            if (at != null) {
                while (next < visible.size && (time(visible[next].at) ?: Instant.EPOCH) < at) out += feedLine(visible[next++])
            }
            out += line
            if (line is ChatLine.Work) {
                pending = line.steps.mapNotNull { (it as? WorkItem.Tool)?.call?.let(QuickResult::of) }
                    .map { ChatLine.Extra("quick-" + it.callId, AssistantExtra.Quick(it)) }
            }
        }
        flush()
        while (next < visible.size) out += feedLine(visible[next++])
        return days(out, zone)
    }

    /**
     * Background records for explicit inspection (`AssistantBackgroundRecords`): merges background transcript rounds
     * and standalone lines with [feed] by real timestamp, ordered newest day first (newest entries first within each
     * day, while multi-line rounds keep their natural reading order internally). Every `day-YYYY-MM-DD` divider is
     * guaranteed globally unique, and pre-existing day / step / end markers are stripped before grouping.
     */
    fun backgroundLines(
        lines: List<ChatLine>,
        feed: List<FeedItem>,
        zone: ZoneId = ZoneId.systemDefault(),
    ): List<ChatLine> {
        val entries = ArrayList<BackgroundEntry>(lines.size + feed.size)
        val seenFeedIds = HashSet<String>(feed.size)
        var order = 0

        val currentRound = ArrayList<ChatLine>()
        var currentRoundOpen = false
        var currentRoundTime: Instant? = null
        var currentRoundHasUser = false
        var currentRoundWorkId: String? = null

        fun flushRound() {
            if (currentRound.isEmpty()) return
            val members = currentRound.toList()
            val at = members.mapNotNull(::backgroundLineTime).maxOrNull()
            entries += BackgroundEntry(members, at, order++)
            currentRound.clear()
            currentRoundOpen = false
            currentRoundTime = null
            currentRoundHasUser = false
            currentRoundWorkId = null
        }

        for (line in lines) {
            if (line is ChatLine.Step || line is ChatLine.End) continue
            if ((line as? ChatLine.Extra)?.payload is AssistantExtra.Day) continue
            val embeddedFeed = (line as? ChatLine.Extra)?.payload as? AssistantExtra.Feed
            if (embeddedFeed != null) {
                flushRound()
                if (seenFeedIds.add(embeddedFeed.item.id)) {
                    entries += BackgroundEntry(listOf(line), time(embeddedFeed.item.at), order++)
                }
                continue
            }

            val lineAt = backgroundLineTime(line)
            if (isStandaloneBackgroundLine(line)) {
                flushRound()
                entries += BackgroundEntry(listOf(line), lineAt, order++)
                continue
            }

            val startsNewRound = when {
                !currentRoundOpen -> true
                line is ChatLine.UserImages -> true
                line is ChatLine.Row && line.row.type == "user" ->
                    currentRoundHasUser || currentRound.any { it !is ChatLine.UserImages } ||
                        crossesBackgroundRoundBoundary(currentRoundTime, lineAt, zone)
                line is ChatLine.Viewed -> {
                    val expectedWork = "w-" + line.id.removePrefix("vi-")
                    currentRoundWorkId != expectedWork && !currentRoundHasUser
                }
                line is ChatLine.EmptyResponse -> {
                    val matchesUser = currentRound.any { it is ChatLine.Row && it.row.id == line.user.id }
                    !matchesUser && (!currentRoundHasUser || crossesBackgroundRoundBoundary(currentRoundTime, lineAt, zone))
                }
                else -> !currentRoundHasUser || crossesBackgroundRoundBoundary(currentRoundTime, lineAt, zone)
            }

            if (startsNewRound) {
                flushRound()
                currentRound += line
                currentRoundOpen = isBackgroundRoundStarter(line) || line is ChatLine.Work
                currentRoundHasUser = (line is ChatLine.Row && line.row.type == "user") || line is ChatLine.UserImages
                currentRoundWorkId = (line as? ChatLine.Work)?.id
                currentRoundTime = lineAt
            } else {
                currentRound += line
                if (line is ChatLine.Row && line.row.type == "user") currentRoundHasUser = true
                if (line is ChatLine.Work) currentRoundWorkId = line.id
                if (lineAt != null && (currentRoundTime == null || lineAt.isAfter(currentRoundTime))) {
                    currentRoundTime = lineAt
                }
            }
        }
        flushRound()

        for (item in feed) {
            if (!seenFeedIds.add(item.id)) continue
            entries += BackgroundEntry(listOf(feedLine(item)), time(item.at), order++)
        }

        if (entries.isEmpty()) return emptyList()

        entries.sortWith(
            Comparator { a, b ->
                when {
                    a.at != null && b.at != null -> {
                        val cmp = b.at.compareTo(a.at)
                        if (cmp != 0) cmp else b.order.compareTo(a.order)
                    }
                    a.at != null -> -1
                    b.at != null -> 1
                    else -> b.order.compareTo(a.order)
                }
            },
        )

        val out = ArrayList<ChatLine>(lines.size + feed.size + 8)
        var lastDay: LocalDate? = null
        for (entry in entries) {
            val d = entry.at?.atZone(zone)?.toLocalDate()
            if (d != null && d != lastDay) {
                out += ChatLine.Extra("day-$d", AssistantExtra.Day(d))
                lastDay = d
            }
            out += entry.lines
        }
        return out
    }

    private data class BackgroundEntry(val lines: List<ChatLine>, val at: Instant?, val order: Int)

    private fun isBackgroundRoundStarter(line: ChatLine): Boolean =
        (line is ChatLine.Row && line.row.type == "user") || line is ChatLine.UserImages

    private fun isStandaloneBackgroundLine(line: ChatLine): Boolean = when (line) {
        is ChatLine.Row -> line.row.item?.compaction != null ||
            line.row.type in setOf("notice", "recap") ||
            line.row.item?.item?.role == "system" ||
            line.row.item?.injected?.let { it.kind == "system" && it.state != "supervise" } == true
        is ChatLine.Recaps,
        is ChatLine.Wakes,
        is ChatLine.Extra,
        is ChatLine.ModeChange,
        is ChatLine.ModelChange,
        is ChatLine.EngineChanged,
        is ChatLine.BotmuxReplies -> true
        else -> false
    }

    private fun crossesBackgroundRoundBoundary(previous: Instant?, next: Instant?, zone: ZoneId): Boolean {
        if (previous == null || next == null) return false
        if (next.isBefore(previous)) return true
        return previous.atZone(zone).toLocalDate() != next.atZone(zone).toLocalDate() &&
            Duration.between(previous, next).toHours() >= 1
    }

    private fun backgroundLineTime(line: ChatLine): Instant? = when (line) {
        is ChatLine.Row -> line.row.end ?: line.row.start
        is ChatLine.UserImages -> line.images.asReversed().firstNotNullOfOrNull { it.time }
        is ChatLine.Work -> line.end ?: line.start ?: line.steps.asReversed().firstNotNullOfOrNull { it.end ?: it.start }
        is ChatLine.ApiError -> line.item.time
        is ChatLine.EmptyResponse -> line.user.time
        is ChatLine.Recaps -> line.items.asReversed().firstNotNullOfOrNull { it.time }
        is ChatLine.Wakes -> line.turn.end
            ?: line.turn.start
            ?: line.turn.wakes.asReversed().firstNotNullOfOrNull { it.time }
            ?: line.drawer.asReversed().firstNotNullOfOrNull(::backgroundLineTime)
        is ChatLine.ModeChange -> time(line.change.at)
        is ChatLine.Extra -> when (val payload = line.payload) {
            is AssistantExtra.Feed -> time(payload.item.at)
            is BackgroundRound -> payload.lines.asReversed().firstNotNullOfOrNull(::backgroundLineTime)
            else -> null
        }
        else -> null
    }

    private fun feedLine(item: FeedItem) = ChatLine.Extra("feed-" + item.id, AssistantExtra.Feed(item))

    private fun days(lines: List<ChatLine>, zone: ZoneId): List<ChatLine> {
        val out = ArrayList<ChatLine>(lines.size + 4)
        var last: LocalDate? = null
        for (line in lines) {
            val t = lineTime(line)
            if (t != null) {
                val d = t.atZone(zone).toLocalDate()
                if (d != last) {
                    out += ChatLine.Extra("day-$d", AssistantExtra.Day(d))
                    last = d
                }
            }
            out += line
        }
        return out
    }

    private fun inputTime(line: ChatLine): Instant? = when (line) {
        is ChatLine.Row -> if (line.row.type == "user") line.row.start else null
        is ChatLine.UserImages -> line.images.firstOrNull()?.time
        // A folded background round (#4314) stands where its first input is: what came before it stays before it.
        is ChatLine.Extra -> (line.payload as? BackgroundRound)?.lines?.firstNotNullOfOrNull(::inputTime)
        else -> null
    }

    private fun lineTime(line: ChatLine): Instant? = when (line) {
        is ChatLine.Row -> line.row.start
        is ChatLine.Work -> line.start
        is ChatLine.ApiError -> line.item.time
        is ChatLine.Extra -> (line.payload as? AssistantExtra.Feed)?.item?.at?.let(::time)
            ?: (line.payload as? BackgroundRound)?.lines?.firstNotNullOfOrNull(::lineTime)
        else -> null
    }

    fun time(iso: String?): Instant? = parseTime(iso)

    /** "Today · Tue, Nov 3", "Yesterday · …", or the date: which one, and whether the year shows (the app words it). */
    fun dayLabel(date: LocalDate, today: LocalDate = LocalDate.now()): DayLabel = DayLabel(date, when (date) {
        today -> DayLabel.Kind.Today
        today.minusDays(1) -> DayLabel.Kind.Yesterday
        else -> if (date.year == today.year) DayLabel.Kind.ThisYear else DayLabel.Kind.OtherYear
    })
}

/**
 * The conversation's tasks, plans and feed for one hub, kept up to date by its `todos`, `assistant_feed` and
 * `task_plan` events and pulled again on (re)connect.
 */
/**
 * The agents going on that no task stands for, in the main conversation's dock (#1113; iOS `DockAgent.shown`): working
 * or waiting for the user, not Persona's own, not an agent of a task not done; one the hub tags with a to-do only when
 * that to-do was made by hand. Waiting first, then the newest. Elsewhere none.
 *
 * A subtask the Agents list folds under its parent is not one of them while the dock shows its parent, or a session
 * above that: as one of these agents, or as an agent of a task not done, whose task the dock shows (#4769,
 * [foldedSubtasks]). One that needs the user stays, and so does a working one whose creator the dock does not show.
 */
fun dockAgents(conversation: String, main: String?, sessions: List<Session>, todos: List<Todo>, hierarchy: Boolean = false): List<Session> {
    if (main.isNullOrBlank() || conversation != main) return emptyList()
    val sessionsByKey = sessions.associateBy { it.key }
    val taskAgents = todos.filter {
        !it.origin.isNullOrBlank() && !it.isClosedForHistory { key -> sessionsByKey[key] }
    }.flatMap { t -> t.activeAgents.map { it.key } }.toSet()
    val manual = todos.filter { it.origin.isNullOrBlank() }.map { it.id }.toSet()
    val rows = foldRows(sessions.map(::AgentSession), hierarchy)
    val going = rows.map { it.session }.filter { !it.assistant && (it.agentState == AgentState.NeedsYou || it.agentState == AgentState.Working) }
        .filter { it.key !in taskAgents && (it.todo?.id?.takeIf(String::isNotBlank)?.let { id -> id in manual } ?: true) }
    val shown = going.mapTo(HashSet()) { it.key } + taskAgents
    val folded = foldedSubtasks(rows) { it.session.key in shown }
    return going.filterNot { it.key.path in folded }
        .sortedWith(compareBy<Session> { it.agentState.priority }.thenByDescending { it.stateSince.orEmpty() }.thenBy { it.key.path })
}

/** Whether a task may be removed from the dock or its detail: not while anything of it runs (iOS `isRemovable`). */
val TaskState.isRemovable: Boolean get() = this != TaskState.Working && this != TaskState.NeedsYou

/**
 * A 404 from the hub's router rather than its handler (iOS TodosLogic.isLegacySpacesRoute): no code at all, or the
 * generic `not_found` with "Not Found". A missing to-do is a 404 with its own message, and keeps the action.
 */
internal fun isLegacySpacesRoute(error: Throwable): Boolean {
    fun read(name: String): Any? = runCatching { error::class.java.methods.firstOrNull { it.name == name && it.parameterCount == 0 }?.invoke(error) }.getOrNull()
    if (read("getStatus") as? Int != 404) return false
    val code = (read("getCode") as? String).orEmpty()
    return code.isEmpty() || (code == "not_found" && error.message == "Not Found")
}
